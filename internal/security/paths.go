package security

import (
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

// pyPath is a pathlib.PurePosixPath: an anchor ("", "/" or "//"; POSIX
// keeps exactly two leading slashes) and the parts after it, with empty and
// "." parts dropped and ".." kept. Path equality and containment follow
// pathlib, so "//a" is not "/a".
type pyPath struct {
	root  string
	parts []string
}

func parsePath(s string) pyPath {
	var p pyPath
	if strings.HasPrefix(s, "/") {
		p.root = "/"
		if strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "///") {
			p.root = "//"
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part != "" && part != "." {
			p.parts = append(p.parts, part)
		}
	}
	return p
}

func (p pyPath) String() string {
	if p.root == "" && len(p.parts) == 0 {
		return "."
	}
	return p.root + strings.Join(p.parts, "/")
}

func (p pyPath) parent() pyPath {
	if len(p.parts) == 0 {
		return p
	}
	return pyPath{root: p.root, parts: p.parts[: len(p.parts)-1 : len(p.parts)-1]}
}

func (p pyPath) name() string {
	if len(p.parts) == 0 {
		return ""
	}
	return p.parts[len(p.parts)-1]
}

func (p pyPath) equal(q pyPath) bool { return p.root == q.root && slices.Equal(p.parts, q.parts) }

// contains is "q == p or p in q.parents".
func (p pyPath) contains(q pyPath) bool {
	return p.root == q.root && len(p.parts) <= len(q.parts) && slices.Equal(p.parts, q.parts[:len(p.parts)])
}

// depth is len(path.parts) (the anchor counts as a part).
func (p pyPath) depth() int {
	if p.root == "" {
		return len(p.parts)
	}
	return len(p.parts) + 1
}

// normpath is posixpath.normpath.
func normpath(path string) string {
	initial := ""
	if strings.HasPrefix(path, "/") {
		initial = "/"
		if strings.HasPrefix(path, "//") && !strings.HasPrefix(path, "///") {
			initial = "//"
		}
	}
	var comps []string
	for _, comp := range strings.Split(path, "/") {
		switch {
		case comp == "" || comp == ".":
		case comp != ".." || (initial == "" && len(comps) == 0) || (len(comps) > 0 && comps[len(comps)-1] == ".."):
			comps = append(comps, comp)
		case len(comps) > 0:
			comps = comps[:len(comps)-1]
		}
	}
	if out := initial + strings.Join(comps, "/"); out != "" {
		return out
	}
	return "."
}

// expandUser is pathlib's expanduser: a leading "~" or "~name" part
// becomes that home directory (HOME for "~"). Names resolve through
// os/user, which without cgo reads /etc/passwd only.
func expandUser(p pyPath) (pyPath, error) {
	if p.root != "" || len(p.parts) == 0 || !strings.HasPrefix(p.parts[0], "~") {
		return p, nil
	}
	var home string
	var account *user.User
	var err error
	if p.parts[0] == "~" {
		var ok bool
		if home, ok = os.LookupEnv("HOME"); !ok {
			account, err = user.LookupId(strconv.Itoa(os.Getuid()))
		}
	} else {
		account, err = user.Lookup(p.parts[0][1:])
	}
	if err != nil {
		return p, errs.Runtime("cannot determine home directory for %s", p.parts[0])
	}
	if account != nil {
		home = account.HomeDir
	}
	expanded := parsePath(strings.TrimRight(home, "/"))
	if expanded.root == "" && len(expanded.parts) == 0 {
		expanded.root = "/"
	}
	expanded.parts = append(expanded.parts, p.parts[1:]...)
	return expanded, nil
}

func lexicalAbsolute(path string) (pyPath, error) {
	p, err := expandUser(parsePath(path))
	if err != nil {
		return p, err
	}
	if p.root == "" {
		return p, errs.Value("path must be absolute: %s", p)
	}
	return parsePath(normpath(p.String())), nil
}

// LexicalAbsolute ports security.lexical_absolute: expand "~", require an
// absolute path and normalise it lexically (posixpath.normpath). It never
// touches the filesystem.
func LexicalAbsolute(path string) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	return p.String(), nil
}

// PathContains ports security.path_contains: path is root or lies below it,
// compared lexically.
func PathContains(root, path string) (bool, error) {
	r, err := lexicalAbsolute(root)
	if err != nil {
		return false, err
	}
	p, err := lexicalAbsolute(path)
	if err != nil {
		return false, err
	}
	return r.contains(p), nil
}

// PathsOverlap ports security.paths_overlap.
func PathsOverlap(left, right string) (bool, error) {
	contains, err := PathContains(left, right)
	if err != nil || contains {
		return contains, err
	}
	return PathContains(right, left)
}

// pathComponents is security._components: "/" and every prefix of the
// lexically absolute path.
func pathComponents(path string) ([]string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return nil, err
	}
	out := []string{"/"}
	for i := range p.parts {
		out = append(out, "/"+strings.Join(p.parts[:i+1], "/"))
	}
	return out, nil
}
