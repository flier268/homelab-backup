package web

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/shlex"
)

// permissionFix is what the operator can run when a service's control
// files or directories have an unsafe owner or mode. Nothing is changed by
// the server.
type permissionFix struct {
	FixCommands []string `json:"fix_commands,omitempty"`
	// ManualReview: a directory above services_root is the problem. It may
	// be shared (/srv, a home directory), so no command is suggested.
	ManualReview bool `json:"manual_review,omitempty"`
}

// servicePermissionFix returns the commands for err, an owner or mode
// problem found in the service directory dir; zero for any other error.
// They cover every problem from root (services_root) down to dir and its
// control files, so the operator does not fix them one error at a time.
// They are never recursive: container data keeps its owner.
func servicePermissionFix(err error, root, dir string) permissionFix {
	r := errs.Remediation(err)
	if r == nil {
		return permissionFix{}
	}
	root, dir = filepath.Clean(root), filepath.Clean(dir)
	if root == "/" || !within(dir, root) {
		if len(r.SuggestedCommand) > 0 {
			return permissionFix{FixCommands: []string{shlex.Join(r.SuggestedCommand)}}
		}
		return permissionFix{ManualReview: true}
	}
	paths := []string{}
	for path := dir; within(path, root); path = filepath.Dir(path) {
		paths = append([]string{path}, paths...)
	}
	for _, name := range slices.Concat([]string{"backup.yaml", ".env"}, composeNames, composeOverrideNames) {
		paths = append(paths, filepath.Join(dir, name))
	}
	// The file err is about may have another name or place.
	if n := len(r.SuggestedCommand); n > 0 && !slices.Contains(paths, r.SuggestedCommand[n-1]) {
		paths = append(paths, r.SuggestedCommand[n-1])
	}
	chown, chmod := []string{"sudo", "chown", "root", "--"}, []string{"sudo", "chmod", "go-w", "--"}
	var fix permissionFix
	for _, command := range []struct {
		argv []string
		bad  func(os.FileInfo) bool
	}{
		{chown, func(info os.FileInfo) bool {
			st, ok := info.Sys().(*syscall.Stat_t)
			return ok && st.Uid != 0 && int(st.Uid) != os.Geteuid()
		}},
		{chmod, func(info os.FileInfo) bool { return info.Mode().Perm()&0o022 != 0 }},
	} {
		argv := command.argv
		for _, path := range paths {
			info, err := os.Lstat(path)
			if err == nil && (info.IsDir() || info.Mode().IsRegular()) && command.bad(info) {
				argv = append(argv, path)
			}
		}
		if len(argv) > len(command.argv) {
			fix.FixCommands = append(fix.FixCommands, shlex.Join(argv))
		}
	}
	_, above := security.ValidateControlDirectory(filepath.Dir(root), false)
	fix.ManualReview = errs.Remediation(above) != nil
	return fix
}

// writeServiceError is writeError for a problem in a service directory.
func writeServiceError(w http.ResponseWriter, status int, err error, root, dir string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
		permissionFix
	}{err.Error(), servicePermissionFix(err, root, dir)})
}
