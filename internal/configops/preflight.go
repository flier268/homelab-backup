package configops

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
)

var geteuid = os.Geteuid

// exit is raise SystemExit('ERROR: ...').
func exit(format string, args ...any) error {
	return errs.ExitMessage("ERROR: " + fmt.Sprintf(format, args...))
}

// ConfigLockPath ports config_lock_path: the lock_file of a protected
// config.yaml, which must be an absolute path.
func ConfigLockPath(configPath string) (string, error) {
	v, err := config.LoadYAML(configPath, true)
	if errs.Is(err, errs.OSError) || errs.Is(err, errs.ValueError) || errs.Is(err, config.YAMLError) {
		return "", exit("cannot securely read %s: %v", configPath, err)
	}
	if err != nil {
		return "", err
	}
	m, _ := v.(map[string]any)
	lock, ok := m["lock_file"].(string)
	if !ok || !strings.HasPrefix(lock, "/") {
		return "", exit("config lock_file must be an absolute path")
	}
	return lock, nil
}

// ValidateLockPath ports validate_lock_path: the lock's parent must be a
// private directory of the effective user and an existing lock a regular
// file of that user.
func ValidateLockPath(lock string) error {
	parent := filepath.Dir(lock)
	var st unix.Stat_t
	if err := unix.Lstat(parent, &st); err != nil {
		return errs.FromOS(&os.PathError{Op: "lstat", Path: parent, Err: err})
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return exit("lock parent is not a real directory: %s", parent)
	}
	if int(st.Uid) != geteuid() || st.Mode&0o022 != 0 {
		return exit("lock parent is not private and root-controlled: %s", parent)
	}
	if err := unix.Lstat(lock, &st); err == unix.ENOENT {
		return nil
	} else if err != nil {
		return errs.FromOS(&os.PathError{Op: "lstat", Path: lock, Err: err})
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != geteuid() {
		return exit("lock file is not a root-owned regular file: %s", lock)
	}
	return nil
}

// PreflightBundle ports preflight_bundle: validate a restored configs/
// directory (members, password, config.yaml, rclone.conf) before anything is
// installed.
//
// Deviation: config.yaml is validated through config.Cfg, which reads it as
// a protected control file (root-owned, not writable by others) where
// Python's load_yaml reads it unprotected, and which applies the
// HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE override.
func PreflightBundle(sourceRoot string) error {
	root := filepath.Join(sourceRoot, "configs")
	passwordPath := filepath.Join(root, "restic-password")
	rclonePath := filepath.Join(root, "rclone.conf")
	configPath := filepath.Join(root, "config.yaml")
	for _, path := range []string{passwordPath, rclonePath, configPath} {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return errs.FromOS(&os.PathError{Op: "lstat", Path: path, Err: err})
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return exit("restored config member is not a regular file: %s", path)
		}
	}
	password, err := os.ReadFile(passwordPath)
	if err != nil {
		return errs.FromOS(err)
	}
	if len(bytes.Trim(password, " \t\n\r\x0b\x0c")) == 0 || bytes.IndexByte(password, 0) >= 0 {
		return exit("restic password must be non-empty and contain no NUL bytes")
	}

	saved := config.CFG
	config.CFG = configPath
	cfg, err := config.Cfg()
	config.CFG = saved
	if err != nil {
		return err
	}
	if cfg["password_file"] != "/etc/homelab-backup/restic-password" {
		return exit("restored config password_file must name the bundled restic password")
	}
	if cfg["rclone_config"] != "/etc/homelab-backup/rclone/rclone.conf" {
		return exit("restored config rclone_config must name the bundled rclone config")
	}

	remotes, err := parseRcloneConfig(rclonePath)
	if err != nil {
		return exit("invalid rclone config: %v", err)
	}
	if len(remotes) == 0 {
		return exit("rclone config must contain at least one remote")
	}
	for name, typ := range remotes {
		if strings.TrimSpace(typ) == "" {
			return exit("rclone remote %s is missing a type", errs.PyRepr(name))
		}
	}
	repository, _ := cfg["repository"].(string)
	if strings.HasPrefix(repository, "rclone:") {
		parts := strings.SplitN(repository, ":", 3)
		if _, ok := remotes[parts[1]]; len(parts) != 3 || parts[1] == "" || !ok {
			return exit("configured repository references a missing rclone remote")
		}
	}
	return nil
}

// parseRcloneConfig reads rclone.conf the way configparser.RawConfigParser
// (strict, '#' and ';' full-line comments, no inline comments, case-folded
// option names) does, and returns the value of each section's "type" option
// (inherited from [DEFAULT]; empty when absent). Parse errors are the
// cases where configparser raises: text before any section, a section or
// option given twice, a line that is neither section nor "key = value".
func parseRcloneConfig(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	if !utf8.Valid(data) {
		return nil, errs.Value("not valid UTF-8")
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")

	options := map[string]map[string]*strings.Builder{} // section -> option -> value
	defaults := map[string]*strings.Builder{}
	var order []string
	var cur map[string]*strings.Builder
	var curName, opt string
	indentLevel := 0
	for n, line := range strings.Split(text, "\n") {
		value := strings.TrimSpace(line)
		if value == "" || value[0] == '#' || value[0] == ';' {
			if value == "" && cur != nil && opt != "" {
				cur[opt].WriteString("\n") // a blank line inside a value
			}
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t\f\v"))
		if cur != nil && opt != "" && indent > indentLevel {
			cur[opt].WriteString("\n" + value)
			continue
		}
		indentLevel = indent
		if value[0] == '[' && strings.LastIndexByte(value, ']') > 1 {
			name := value[1:strings.LastIndexByte(value, ']')]
			opt = ""
			switch _, seen := options[name]; {
			case seen:
				return nil, errs.Value("section %s already exists", errs.PyRepr(name))
			case name == "DEFAULT":
				cur = defaults
			default:
				cur = map[string]*strings.Builder{}
				options[name], curName = cur, name
				order = append(order, name)
			}
			continue
		}
		if cur == nil {
			return nil, errs.Value("line %d: file contains no section headers", n+1)
		}
		i := strings.IndexAny(value, "=:")
		if i < 0 || strings.TrimSpace(value[:i]) == "" {
			return nil, errs.Value("line %d: cannot parse %s", n+1, errs.PyRepr(value))
		}
		opt = strings.ToLower(strings.TrimSpace(value[:i]))
		if _, dup := cur[opt]; dup {
			return nil, errs.Value("option %s in section %s already exists", errs.PyRepr(opt), errs.PyRepr(curName))
		}
		cur[opt] = &strings.Builder{}
		cur[opt].WriteString(strings.TrimSpace(value[i+1:]))
	}
	types := map[string]string{}
	for _, name := range order {
		if v, ok := options[name]["type"]; ok {
			types[name] = v.String()
		} else if v, ok := defaults["type"]; ok {
			types[name] = v.String()
		} else {
			types[name] = ""
		}
	}
	return types, nil
}
