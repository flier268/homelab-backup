package backup

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/identity"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// caught reports whether err is one of kinds.
func caught(err error, kinds ...*errs.Kind) bool {
	return slices.ContainsFunc(kinds, func(k *errs.Kind) bool { return errs.Is(err, k) })
}

// validationKinds are the errors of the per-manifest checks that CmdValidate
// reports as problems instead of ending the command.
var validationKinds = []*errs.Kind{errs.OS, errs.Invalid, errs.Failed, errs.MissingKey, errs.WrongType}

func consistencyMode(m types.ServiceManifest) any {
	consistency, _ := m["consistency"].(map[string]any)
	return consistency["mode"]
}

// validateActions checks that every action's user exists and its
// executable is trusted.
func validateActions(m types.ServiceManifest) error {
	operations := []string{"backup"}
	if actions.ActionStyle(m) == "nested" {
		operations = actions.ActionOperations
	}
	for _, operation := range operations {
		for _, phase := range actions.ActionPhases {
			for _, action := range actions.ActionEntries(m, operation, phase) {
				command := []string{"/bin/bash"}
				if items, _ := action["command"].([]any); len(items) > 0 {
					command = command[:0]
					for _, item := range items {
						command = append(command, fmt.Sprint(item))
					}
				}
				runAs, err := identity.ActionUser(action)
				if err != nil {
					return err
				}
				if _, err := identity.AccountFor(runAs); err != nil {
					return err
				}
				executable, err := actions.ActionExecutable(command, runAs)
				if err != nil {
					return err
				}
				if executable == "" {
					return errs.Failedf("action %s executable is missing: %s", errs.Quote(str(action["name"])), command[0])
				}
			}
		}
	}
	return nil
}

// validateSchema runs the per-manifest checks of CmdValidate. schemaValid
// tells whether the manifest itself was valid.
func validateSchema(m types.ServiceManifest) (schemaValid bool, err error) {
	if err := manifest.ValidateManifest(m); err != nil {
		return false, err
	}
	actions.WarnLegacyActions(m)
	if err := validateActions(m); err != nil {
		return true, err
	}
	if consistencyMode(m) == "snapshot" {
		for _, executable := range []string{"btrfs", "findmnt"} {
			if !which(executable) {
				return true, errs.Failedf("snapshot mode requires command: %s", executable)
			}
		}
	}
	return true, nil
}

type readyManifest struct {
	m     types.ServiceManifest
	label string
}

// CmdValidate checks every manifest (disabled ones
// included), the control roots and files, the required commands and the
// Docker preflight, then each runtime source. Every problem is collected;
// any problem prints the VALIDATION FAILED summary and returns
// exit status 1.
func CmdValidate(c types.GlobalConfig) error {
	var problems []string
	report := func(context string, err error) {
		message := errs.FormatRemediable(context, err)
		fmt.Fprintf(stdio.Err, "ERROR: %s\n", message)
		problems = append(problems, message)
	}
	ms, err := loadManifests(c, true, report)
	if err != nil {
		return err
	}
	for _, key := range []string{"staging_root", "restore_root"} {
		if _, err := validateControlRoot(str(c[key]), false); err != nil {
			if !caught(err, errs.OS, errs.Invalid, errs.Failed) {
				return err
			}
			problems = append(problems, errs.FormatRemediable(key+" is unsupported", err))
		}
	}
	var schemaValid []types.ServiceManifest
	var ready []readyManifest
	for _, m := range ms {
		label := fmt.Sprintf("%s (%s)", manifest.ServiceLabel(m), str(m["_path"]))
		fmt.Fprintf(stdio.Out, "\n== Validating %s ==\n", label)
		valid, err := validateSchema(m)
		if valid {
			schemaValid = append(schemaValid, m)
		}
		if err != nil {
			if !caught(err, validationKinds...) {
				return err
			}
			report(label, err)
			continue
		}
		ready = append(ready, readyManifest{m, label})
	}
	needsDocker := slices.ContainsFunc(schemaValid, manifest.RequiresDocker)
	repository, rcloneConfig := str(c["repository"]), str(c["rclone_config"])
	usesRclone := strings.HasPrefix(repository, "rclone:")
	required := []string{"restic", "rsync"}
	if usesRclone || rcloneConfig != "" {
		required = []string{"restic", "rclone", "rsync"}
	}
	if usesRclone && rcloneConfig == "" {
		problems = append(problems, "repository "+repository+" uses rclone but rclone_config is not set")
	}
	if needsDocker {
		required = append([]string{runner.DockerCommand()}, required...)
	}
	for _, command := range required {
		if !which(command) {
			problems = append(problems, "missing command: "+command)
		}
	}
	if needsDocker && which(runner.DockerCommand()) {
		if _, err := validateDockerEnvironment(); err != nil {
			if !caught(err, errs.OS, errs.Invalid, errs.Failed) {
				return err
			}
			problems = append(problems, errs.FormatRemediable("Docker environment is unsupported", err))
		}
		if _, err := run([]string{runner.DockerCommand(), "compose", "version"}, runner.Options{}); err != nil {
			ce, ok := runner.AsCommandError(err)
			if !ok {
				return err
			}
			runner.PrintCommandFailure(ce, "Docker Compose is unavailable")
			problems = append(problems, "docker compose version failed")
		}
		present, err := volumeHelperImagePresent(c)
		if err != nil {
			return err
		}
		if !present {
			image := str(c["volume_helper_image"])
			if volumeHelperDockerfile() != "" {
				fmt.Fprintf(stdio.Err, "WARNING: Docker helper image %s is missing; it will be rebuilt automatically on the next volume backup\n", image)
			} else {
				problems = append(problems, "missing Docker helper image: "+image)
			}
		}
	}
	for _, key := range []string{"password_file", "rclone_config", "repository_env_file"} {
		if key != "password_file" && str(c[key]) == "" {
			continue
		}
		if _, err := validateControlFile(str(c[key])); err != nil {
			if !caught(err, errs.OS, errs.Invalid) {
				return err
			}
			problems = append(problems, errs.FormatRemediable("unsafe config file "+str(c[key]), err))
		}
	}
	enabled := func(m types.ServiceManifest) bool { // enabled unless set to false
		v, ok := m["enabled"]
		return !ok || (v != nil && v != false)
	}
	if !slices.ContainsFunc(ms, enabled) {
		problems = append(problems, fmt.Sprintf("no enabled backup.yaml manifests found under %s/", str(c["services_root"])))
	}
	for _, r := range ready {
		err := validateRuntime(c, r.m)
		switch {
		case err == nil:
			fmt.Fprintf(stdio.Out, "OK: %s\n", r.label)
		case isCommandError(err):
			problems = append(problems, r.label+": Docker Compose configuration failed")
		case caught(err, validationKinds...):
			report(r.label, err)
		default:
			return err
		}
	}
	if len(problems) > 0 {
		fmt.Fprintln(stdio.Err, "\nVALIDATION FAILED")
		for _, item := range problems {
			fmt.Fprintf(stdio.Err, "  - %s\n", item)
		}
		return errs.Exit(1)
	}
	fmt.Fprintf(stdio.Out, "\nOK: %d service manifest(s) validated\n", len(ms))
	return nil
}

func isCommandError(err error) bool {
	_, ok := runner.AsCommandError(err)
	return ok
}

// validateRuntime is the runtime-source check of one manifest.
func validateRuntime(c types.GlobalConfig, m types.ServiceManifest) error {
	var model map[string]any
	if manifest.RequiresDocker(m) {
		if _, _, err := manifest.ValidateComposeControls(m); err != nil {
			return err
		}
		var err error
		if model, err = composeModel(m); err != nil {
			return err
		}
	}
	return validateRuntimeSources(c, m, model, consistencyMode(m) == "hooks")
}
