package restic

import (
	"fmt"
	"regexp"
	"slices"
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
	s, _ := v.(string)
	return s
}

// Env returns the parent environment plus RESTIC_REPOSITORY,
// RESTIC_PASSWORD_FILE and RESTIC_CACHE_DIR. When rclone_config is set it
// also sets RCLONE_CONFIG and, when rclone.bwlimit is non-empty,
// RCLONE_BWLIMIT. When repository_env_file is set its KEY=VALUE lines (the
// backend credentials, e.g. AWS_ACCESS_KEY_ID) are added. Every configured
// file must be a protected regular file; the env file must also be private.
func Env(c types.GlobalConfig) (map[string]string, error) {
	password, err := security.ValidateControlFile(str(c["password_file"]))
	if err != nil {
		return nil, err
	}
	var rclone string
	if path := str(c["rclone_config"]); path != "" {
		if rclone, err = security.ValidateControlFile(path); err != nil {
			return nil, err
		}
	}
	var extra map[string]string
	if path := str(c["repository_env_file"]); path != "" {
		text, err := security.ReadControlText(path, security.ControlFileOptions{Private: true})
		if err != nil {
			return nil, err
		}
		if extra, err = ParseEnvFile(path, text); err != nil {
			return nil, err
		}
	}
	env := runner.Environ()
	for k, v := range extra {
		env[k] = v
	}
	env["RESTIC_REPOSITORY"] = str(c["repository"])
	env["RESTIC_PASSWORD_FILE"] = password
	env["RESTIC_CACHE_DIR"] = str(c["cache_root"])
	if rclone != "" {
		env["RCLONE_CONFIG"] = rclone
		rc, _ := c["rclone"].(map[string]any)
		if bw := str(rc["bwlimit"]); bw != "" {
			env["RCLONE_BWLIMIT"] = bw
		}
	}
	return env, nil
}

var envKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// reservedEnv lists keys an env file must not set: backupctl owns them, or
// they change how every child program is loaded.
var reservedEnv = []string{
	"RESTIC_REPOSITORY", "RESTIC_REPOSITORY_FILE", "RESTIC_PASSWORD",
	"RESTIC_PASSWORD_FILE", "RESTIC_PASSWORD_COMMAND", "RESTIC_CACHE_DIR",
	"RCLONE_CONFIG", "RCLONE_BWLIMIT", "PATH", "HOME", "IFS", "SHELL",
}

// ParseEnvFile parses repository_env_file: one KEY=VALUE per line, blank
// lines and lines starting with "#" ignored, no quoting or expansion (the
// value is everything after the first "=").
func ParseEnvFile(path, text string) (map[string]string, error) {
	env := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envKey.MatchString(key) {
			return nil, errs.Invalidf("%s:%d: expected KEY=VALUE with an upper-case KEY", path, i+1)
		}
		if slices.Contains(reservedEnv, key) || strings.HasPrefix(key, "LD_") {
			return nil, errs.Invalidf("%s:%d: %s must not be set here", path, i+1, key)
		}
		if _, dup := env[key]; dup {
			return nil, errs.Invalidf("%s:%d: %s is set twice", path, i+1, key)
		}
		env[key] = value
	}
	return env, nil
}

// ClearStaleLocks runs plain "restic unlock"
// (never --remove-all), best effort. A failure is a WARNING and false.
func ClearStaleLocks(c types.GlobalConfig) bool {
	env, err := Env(c)
	if err == nil {
		_, err = run([]string{"restic", "unlock"}, runner.Options{Env: env})
	}
	if errs.KeepPending(err) {
		return false
	}
	if err != nil {
		fmt.Fprintf(stdio.Err, "WARNING: could not clear stale restic locks: %v\n", err)
		return false
	}
	return true
}
