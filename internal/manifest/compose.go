package manifest

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// run is replaced by tests; see package runner.
var run runner.Func = runner.Run

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// section returns m[key] as a mapping, or nil when it is absent or not one.
func section(m map[string]any, key string) map[string]any {
	s, _ := m[key].(map[string]any)
	return s
}

// joinPath joins value onto dir lexically: empty and "." components are
// dropped and ".." is kept. A relative value is joined to dir.
func joinPath(dir, value string) string {
	abs := strings.HasPrefix(value, "/")
	if !abs {
		value = dir + "/" + value
	}
	var parts []string
	for _, p := range strings.Split(value, "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	lead := "/"
	if strings.HasPrefix(value, "//") && !strings.HasPrefix(value, "///") {
		lead = "//"
	}
	if len(parts) == 0 {
		if strings.HasPrefix(value, "/") {
			return lead
		}
		return "."
	}
	if strings.HasPrefix(value, "/") {
		return lead + strings.Join(parts, "/")
	}
	return strings.Join(parts, "/")
}

// SourcePath returns a path source's directory, joined to the
// manifest directory when relative.
func SourcePath(m types.ServiceManifest, source map[string]any) string {
	return joinPath(str(m["_dir"]), str(source["path"]))
}

func serviceControlPath(m types.ServiceManifest, value string) (string, error) {
	return security.LexicalAbsolute(joinPath(str(m["_dir"]), value))
}

// ManifestTarget returns the manifest file itself.
func ManifestTarget(m types.ServiceManifest) (string, error) {
	if p, ok := m["_path"]; ok {
		return security.LexicalAbsolute(str(p))
	}
	return security.LexicalAbsolute(joinPath(str(m["_dir"]), "backup.yaml"))
}

// ComposeFilePaths returns the absolute paths of the Compose files of m
// (compose.yaml by default).
func ComposeFilePaths(m types.ServiceManifest) ([]string, error) {
	files := []string{"compose.yaml"}
	if v, ok := section(m, "compose")["files"].([]any); ok {
		files = files[:0]
		for _, f := range v {
			files = append(files, str(f))
		}
	}
	out := make([]string, len(files))
	for i, f := range files {
		p, err := serviceControlPath(m, f)
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

// ComposeEnvPath returns the absolute path of the Compose env file; "" means
// no env_file.
func ComposeEnvPath(m types.ServiceManifest) (string, error) {
	value, _ := section(m, "compose")["env_file"].(string)
	if value == "" {
		return "", nil
	}
	return serviceControlPath(m, value)
}

// ComposeControlPaths returns the Compose files and the env file, if any.
func ComposeControlPaths(m types.ServiceManifest) ([]string, error) {
	paths, err := ComposeFilePaths(m)
	if err != nil {
		return nil, err
	}
	env, err := ComposeEnvPath(m)
	if err != nil {
		return nil, err
	}
	if env != "" {
		paths = append(paths, env)
	}
	return paths, nil
}

// PathSourceControlOverlap returns
// the kind ("manifest" or "Compose control") and path of a forbidden
// protected-control overlap, or an empty kind. Exact Compose control-file
// sources are allowed: restore defers them and publishes them atomically.
func PathSourceControlOverlap(m types.ServiceManifest, source map[string]any) (kind, control string, err error) {
	target, err := security.LexicalAbsolute(SourcePath(m, source))
	if err != nil {
		return "", "", err
	}
	manifestFile, err := ManifestTarget(m)
	if err != nil {
		return "", "", err
	}
	overlap, err := security.PathsOverlap(target, manifestFile)
	if err != nil {
		return "", "", err
	}
	if overlap {
		return "manifest", manifestFile, nil
	}
	if section(m, "consistency")["mode"] == "files" {
		return "", "", nil
	}
	controls, err := ComposeControlPaths(m)
	if err != nil {
		return "", "", err
	}
	for _, c := range controls {
		if target == c {
			continue
		}
		if overlap, err := security.PathsOverlap(target, c); err != nil {
			return "", "", err
		} else if overlap {
			return "Compose control", c, nil
		}
	}
	return "", "", nil
}

// ComposeCmd returns the docker compose prefix naming only the
// manifest's protected control files, never the implicit .env.
func ComposeCmd(m types.ServiceManifest) ([]string, error) {
	dir, err := security.LexicalAbsolute(str(m["_dir"]))
	if err != nil {
		return nil, err
	}
	cmd := []string{runner.DockerCommand(), "compose", "--project-directory", dir}
	files, env, err := composeControls(m, false)
	if err != nil {
		return nil, err
	}
	if env == "" {
		env = "/dev/null"
	}
	cmd = append(cmd, "--env-file", env)
	for _, f := range files {
		cmd = append(cmd, "-f", f)
	}
	return cmd, nil
}

// ValidateComposeControls checks m's Compose files (protected: root-owned,
// not group/world writable) and its env file, which holds secrets and must
// also be private (no group/other access). Backup, validate and the web UI
// require it; ComposeCmd only checks protection, so a restore can still
// run Compose with a readable env file from an older snapshot. It returns
// the absolute paths; env is "" when m has no env_file.
func ValidateComposeControls(m types.ServiceManifest) (files []string, env string, err error) {
	return composeControls(m, true)
}

func composeControls(m types.ServiceManifest, private bool) (files []string, env string, err error) {
	if env, err = ComposeEnvPath(m); err != nil {
		return nil, "", err
	}
	if env != "" {
		validate := security.ValidateControlFile
		if private {
			validate = security.ValidatePrivateControlFile
		}
		if env, err = validate(env); err != nil {
			return nil, "", err
		}
	}
	if files, err = ComposeFilePaths(m); err != nil {
		return nil, "", err
	}
	for i, f := range files {
		if files[i], err = security.ValidateControlFile(f); err != nil {
			return nil, "", err
		}
	}
	return files, env, nil
}

// ComposeEnv returns a deterministic environment without Compose
// self-configuration (COMPOSE_FILE and friends). Include snapd’s system
// launcher directories after the standard executable directories.
func ComposeEnv() map[string]string {
	return map[string]string{
		"HOME":   "/root",
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
		"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/snap/bin:/var/lib/snapd/snap/bin",
	}
}

// ComposeRun runs docker compose for m. opts.Dir defaults to the manifest directory
// and opts.Env is always ComposeEnv. runFn nil means the real runner.
func ComposeRun(m types.ServiceManifest, args []string, opts runner.Options, runFn runner.Func) (runner.Result, error) {
	if runFn == nil {
		runFn = run
	}
	if opts.Dir == "" {
		opts.Dir = str(m["_dir"])
	}
	opts.Env = ComposeEnv()
	cmd, err := ComposeCmd(m)
	if err != nil {
		return runner.Result{}, err
	}
	return runFn(append(cmd, args...), opts)
}

// ComposeModel returns the parsed "docker compose config
// --format json". A failing docker command is reported on stderr with hints
// and the CommandError is returned.
func ComposeModel(m types.ServiceManifest) (map[string]any, error) {
	result, err := ComposeRun(m, []string{"config", "--format", "json"}, runner.Options{Capture: true}, nil)
	if err != nil {
		if ce, ok := runner.AsCommandError(err); ok {
			runner.PrintCommandFailure(ce, fmt.Sprintf(
				"Compose configuration validation failed for service '%s' (%s)", ServiceLabel(m), str(m["_path"])))
			fmt.Fprintln(stdio.Err, "  diagnostic hints:")
			fmt.Fprintln(stdio.Err, "    - Check that every compose.files entry exists.")
			fmt.Fprintln(stdio.Err, "    - Check compose.env_file and ${VAR:?message} expressions.")
			fmt.Fprintln(stdio.Err, "    - Run the printed docker compose command from the shown directory.")
		}
		return nil, err
	}
	var model map[string]any
	if err := json.Unmarshal([]byte(result.Stdout), &model); err != nil {
		return nil, errs.Failedf("invalid JSON from docker compose config: %v", err)
	}
	return model, nil
}

// ActualVolumeName returns the Docker volume behind a
// volume source. model is the Compose model; nil means ask Compose.
func ActualVolumeName(m types.ServiceManifest, item map[string]any, model map[string]any) (string, error) {
	if truthy(item["name"]) {
		return ValidateDockerVolumeName(item["name"], "")
	}
	key := item["compose_volume"]
	if !truthy(key) {
		return "", errs.Invalidf("volume %s needs name or compose_volume", str(item["id"]))
	}
	if model == nil {
		var err error
		if model, err = ComposeModel(m); err != nil {
			return "", err
		}
	}
	volumes, _ := model["volumes"].(map[string]any)
	volume, _ := volumes[str(key)].(map[string]any)
	if len(volume) == 0 {
		return "", errs.Invalidf("compose volume key not found: %s", str(key))
	}
	name := volume["name"]
	if !truthy(name) {
		name = key
	}
	return ValidateDockerVolumeName(name, "")
}
