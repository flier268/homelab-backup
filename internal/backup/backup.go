package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

func str(v any) string {
	s, _ := v.(string)
	return s
}

// RetentionCmd returns the restic forget command for m.
func RetentionCmd(c types.GlobalConfig, m types.ServiceManifest, prune, dryRun bool) []string {
	cmd := []string{"restic", "forget", "--host", str(c["host_id"]), "--tag", "service:" + str(m["service"]),
		"--group-by", "host,tags"}
	retention, _ := m["retention"].(map[string]any)
	for _, flag := range manifest.RetentionFlags {
		if value, ok := retention[flag[0]]; ok {
			cmd = append(cmd, flag[1], fmt.Sprint(value))
		}
	}
	if prune {
		cmd = append(cmd, "--prune")
	}
	if dryRun {
		cmd = append(cmd, "--dry-run")
	}
	return cmd
}

// workflow is the state of one BackupOne run.
type workflow struct {
	c             types.GlobalConfig
	m             types.ServiceManifest
	allowLowSpace bool
	service       string
	label         string
	started       time.Time
	state         types.BackupState
}

// BackupOne backs up one service. The caller holds the
// global lock.
func BackupOne(c types.GlobalConfig, m types.ServiceManifest, allowLowSpace bool) error {
	w := &workflow{c: c, m: m, allowLowSpace: allowLowSpace, service: str(m["service"]), label: manifest.ServiceLabel(m)}
	return w.execute()
}

func (w *workflow) execute() error {
	if err := manifest.ValidateManifest(w.m); err != nil {
		return err
	}
	if err := w.markRunning(); err != nil {
		return err
	}
	stage, err := w.prepareStage()
	if err != nil {
		return w.recordPrecommitFailure(err, "staging")
	}
	if err := w.commitSnapshot(stage); err != nil {
		return w.recordPrecommitFailure(err, "restic")
	}
	var postcommit []error
	for _, step := range []func() error{
		func() error {
			return w.postcommitStep(func() error { return removeStage(stage) }, "staging cleanup", "cleanup")
		},
		func() error {
			return w.postcommitStep(func() error { _, err := runSuccessActions(w.m); return err }, "on_success actions", "on_success")
		},
		w.markSuccess,
	} {
		if err := step(); err != nil {
			if !errs.Is(err, errs.Recoverable) {
				return err
			}
			postcommit = append(postcommit, err)
		}
	}
	if len(postcommit) == 0 {
		return nil
	}
	primary := postcommit[0]
	for _, secondary := range postcommit[1:] {
		primary = errs.AddNote(primary, fmt.Sprintf("Additional post-commit failure: %s", secondary))
	}
	return primary
}

// failureActions returns the on_failure run for err as a cleanup action.
func (w *workflow) failureActions(err error, phase string) func() error {
	return func() error {
		_, actionErr := runFailureActions(w.m, err, phase)
		return actionErr
	}
}

func (w *workflow) markRunning() error {
	w.started = now()
	state, err := loadState(w.c, w.service)
	if err != nil {
		return err
	}
	if state == nil {
		state = types.BackupState{}
	}
	w.state = state
	stamp := backupstate.FormatISO(w.started)
	state["service"] = w.service
	state["last_attempt_at"] = stamp
	state["last_result"] = "running"
	state["last_error"] = nil
	if _, ok := state["first_seen_at"]; !ok {
		state["first_seen_at"] = stamp
	}
	if err := saveState(w.c, w.service, state); err != nil {
		if errs.Is(err, errs.Recoverable) {
			runner.RunCleanup(&err, "on_failure actions", w.failureActions(err, "state"))
		}
		return err
	}
	return nil
}

func (w *workflow) prepareStage() (string, error) {
	// The env file holds secrets: refuse it while group/others can read it.
	if manifest.RequiresDocker(w.m) {
		if _, _, err := manifest.ValidateComposeControls(w.m); err != nil {
			return "", err
		}
	}
	stage, err := stageService(w.c, w.m, w.allowLowSpace)
	if err != nil {
		return "", err
	}
	return stage, checkSpace(w.c, w.m, stage, 0, w.allowLowSpace)
}

func (w *workflow) commitSnapshot(stage string) error {
	env, err := resticEnv(w.c)
	if err != nil {
		return err
	}
	_, err = run([]string{"restic", "backup", ".", "--host", str(w.c["host_id"]), "--tag", "service:" + w.service},
		runner.Options{Dir: stage, Env: env})
	return err
}

func (w *workflow) duration(finished time.Time) any {
	return backupstate.DurationNumber(finished.Sub(w.started))
}

// recordPrecommitFailure runs the on_failure actions, removes the partial
// stage and records the failed state; none of their failures replaces err.
func (w *workflow) recordPrecommitFailure(err error, phase string) error {
	if !errs.Is(err, errs.Recoverable) {
		return err
	}
	runner.RunCleanup(&err, "on_failure actions", w.failureActions(err, phase))
	if root := str(w.c["staging_root"]); root != "" {
		partial := filepath.Join(root, w.service)
		runner.RunCleanup(&err, "remove partial staging for "+w.label, func() error {
			if _, statErr := os.Lstat(partial); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					return nil
				}
				return errs.FromOS(statErr)
			}
			return removeStage(partial)
		})
	}
	finished := now()
	w.state["last_finished_at"] = backupstate.FormatISO(finished)
	w.state["last_result"] = "failed"
	w.state["last_duration_seconds"] = w.duration(finished)
	w.state["last_error"] = err.Error()
	runner.RunCleanup(&err, "save failed backup state for "+w.label, func() error {
		return saveState(w.c, w.service, w.state)
	})
	return err
}

// postcommitStep runs one step after the restic commit; a failure is
// reported and triggers the on_failure actions.
func (w *workflow) postcommitStep(step func() error, what, phase string) error {
	err := step()
	if err == nil || !errs.Is(err, errs.Recoverable) {
		return err
	}
	fmt.Fprintf(stdio.Err, "ERROR: Restic backup for %s completed, but %s failed: %v\n", w.label, what, err)
	runner.RunCleanup(&err, "on_failure actions", w.failureActions(err, phase))
	return err
}

// markSuccess records the success state. Retention runs only in weekly
// maintenance, so last_retention_error is left as maintenance recorded it.
// Completion is the schedule watermark: cron occurrences reached while this
// backup ran are skipped rather than queued.
func (w *workflow) markSuccess() error {
	return w.postcommitStep(func() error {
		finished := now()
		stamp := backupstate.FormatISO(finished)
		w.state["last_success_at"] = stamp
		w.state["last_finished_at"] = stamp
		w.state["last_result"] = "success"
		w.state["last_duration_seconds"] = w.duration(finished)
		w.state["last_error"] = nil
		return saveState(w.c, w.service, w.state)
	}, "state update", "state")
}

// BackupArgs are the arguments of "backupctl backup".
type BackupArgs struct {
	Services      []string
	AllowLowSpace bool
}

// CmdBackup backs up the named services (or every enabled one) under the
// global lock. One service failing does not stop the others; the failures
// are summarised at the end and the command exits with status 1.
func CmdBackup(c types.GlobalConfig, args BackupArgs) error {
	var failures runner.FailureSummary
	var ms []types.ServiceManifest
	if len(args.Services) > 0 {
		seen := map[string]bool{}
		for _, name := range args.Services {
			if seen[name] {
				continue
			}
			seen[name] = true
			m, err := loadManifest(c, name)
			if err != nil {
				if !errs.Is(err, errs.Recoverable) {
					return err
				}
				failures.RecordException(name, err, runner.RecordOptions{
					Message:      "ERROR: cannot load service " + name + ": {error}",
					SummaryError: "manifest loading failed: " + err.Error(),
				})
				continue
			}
			ms = append(ms, m)
		}
	} else {
		var err error
		ms, err = loadManifests(c, false, func(path string, err error) {
			failures.RecordException(path, err, runner.RecordOptions{
				Message:      "ERROR: cannot load manifest " + path + ": {error}",
				SummaryError: "manifest loading failed: " + err.Error(),
			})
		})
		if err != nil {
			return err
		}
	}
	if err := backupLocked(c, ms, args.AllowLowSpace, &failures); err != nil {
		return err
	}
	return failures.RaiseIfAny("BACKUP FAILURES")
}

func backupLocked(c types.GlobalConfig, ms []types.ServiceManifest, allowLowSpace bool, failures *runner.FailureSummary) error {
	held, err := lock.Acquire(str(c["lock_file"]), lock.Options{})
	if errors.Is(err, lock.ErrBusy) {
		return errs.Die("another backupctl process is running")
	}
	if err != nil {
		return err
	}
	defer held.Release()
	if len(ms) > 0 {
		clearStaleResticLocks(c)
	}
	for _, m := range ms {
		label := manifest.ServiceLabel(m)
		err := backupOne(c, m, allowLowSpace)
		backupResult(c, str(m["service"]), label, err, describe(err))
		if err != nil {
			if !errs.Is(err, errs.Recoverable) {
				return err
			}
			failures.RecordException(label, err, runner.RecordOptions{
				Message:        "ERROR: backup failed for " + label + ": {error}",
				CommandContext: "Backup failed for " + label,
			})
		}
	}
	return nil
}

// describe is the failure detail of a backup notification ("" for nil).
func describe(err error) string {
	if err == nil {
		return ""
	}
	return runner.DescribeFailure(err)
}

// CmdInit initialises the restic repository.
func CmdInit(c types.GlobalConfig) error {
	env, err := resticEnv(c)
	if err != nil {
		return err
	}
	_, err = run([]string{"restic", "init"}, runner.Options{Env: env})
	return err
}

// RepoTestUninitialised is the exit status of "backupctl repo-test" when
// the repository location is reachable but holds no restic repository
// (restic's own status 10 for this case).
const RepoTestUninitialised = 10

// resticNoRepository is how restic before 0.17 (which had no status 10)
// reports a location without a repository.
var resticNoRepository = []string{"Is there a repository at the following location?", "repository does not exist"}

// CmdRepoTest checks that the configured repository is reachable, opens
// with the password and is initialised, with "restic cat config". It
// prints OK or the reason and returns exit status 0, 10 (reachable but not
// initialised: run "backupctl repo init") or 1.
func CmdRepoTest(c types.GlobalConfig) error {
	env, err := resticEnv(c)
	if err != nil {
		return err
	}
	repository := RedactRepository(str(c["repository"]))
	res, err := run([]string{"restic", "cat", "config", "--no-lock"}, runner.Options{Env: env, Capture: true, NoCheck: true, Timeout: 5 * time.Minute})
	if err != nil {
		return err
	}
	switch {
	case res.ReturnCode == 0:
		fmt.Fprintf(stdio.Out, "OK: repository %s is reachable and initialised\n", repository)
		return nil
	case res.ReturnCode == RepoTestUninitialised || containsAny(res.Stderr, resticNoRepository):
		fmt.Fprintf(stdio.Err, "ERROR: repository %s is not initialised; run \"backupctl repo init\"\n", repository)
		return errs.Exit(RepoTestUninitialised)
	}
	if detail := strings.TrimSpace(res.Stderr); detail != "" {
		fmt.Fprintln(stdio.Err, detail)
	}
	return errs.Die(fmt.Sprintf("repository %s is unreachable or the password is wrong (restic exit status %d)", repository, res.ReturnCode))
}

// RedactRepository hides the password of a URL-style repository
// ("rest:https://user:secret@host/" becomes "rest:https://user:***@host/").
func RedactRepository(repository string) string {
	scheme, rest, ok := strings.Cut(repository, "://")
	if !ok {
		return repository
	}
	host, path, _ := strings.Cut(rest, "/")
	userinfo, hostname, ok := strings.Cut(host, "@")
	if !ok {
		return repository
	}
	if user, _, hasPassword := strings.Cut(userinfo, ":"); hasPassword {
		userinfo = user + ":***"
	}
	redacted := scheme + "://" + userinfo + "@" + hostname
	if strings.Contains(rest, "/") {
		redacted += "/" + path
	}
	return redacted
}

func containsAny(s string, fragments []string) bool {
	for _, f := range fragments {
		if strings.Contains(s, f) {
			return true
		}
	}
	return false
}
