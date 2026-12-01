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
// keeps exactly two leading slashes) and the parts after it, with empty
// and "." parts dropped and ".." kept.
type pyPath struct {
	root  string
	parts []string
}

func parsePath(s string) pyPath {
	var p pyPath
	if strings.HasPrefix(s, "/") {
		if strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "///") {
			p.root = "//"
		} else {
			p.root = "/"
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part != "" && part != "." {
			p.parts = append(p.parts, part)
		}
	}
	return p
}

// String is str(path).
func (p pyPath) String() string {
	if p.root == "" && len(p.parts) == 0 {
		return "."
	}
	return p.root + strings.Join(p.parts, "/")
}

// allParts is path.parts (the anchor counts as a part).
func (p pyPath) allParts() []string {
	if p.root == "" {
		return p.parts
	}
	return append([]string{p.root}, p.parts...)
}

func (p pyPath) isAbsolute() bool { return p.root != "" }

// parent is path.parent.
func (p pyPath) parent() pyPath {
	if len(p.parts) == 0 {
		return p
	}
	return pyPath{root: p.root, parts: p.parts[:len(p.parts)-1]}
}

// name is path.name.
func (p pyPath) name() string {
	if len(p.parts) == 0 {
		return ""
	}
	return p.parts[len(p.parts)-1]
}

func (p pyPath) equal(q pyPath) bool {
	return p.root == q.root && slices.Equal(p.parts, q.parts)
}

// isParentOf is "p in q.parents".
func (p pyPath) isParentOf(q pyPath) bool {
	return p.root == q.root && len(p.parts) < len(q.parts) && slices.Equal(p.parts, q.parts[:len(p.parts)])
}

// lessPath is PurePath.__lt__ in Python 3.12: str(path) split on "/" and
// compared as lists.
func lessPath(a, b pyPath) bool {
	return slices.Compare(strings.Split(a.String(), "/"), strings.Split(b.String(), "/")) < 0
}

// normpath is posixpath.normpath.
func normpath(path string) string {
	if path == "" {
		return "."
	}
	initial := 0
	if strings.HasPrefix(path, "/") {
		initial = 1
		if strings.HasPrefix(path, "//") && !strings.HasPrefix(path, "///") {
			initial = 2
		}
	}
	var comps []string
	for _, comp := range strings.Split(path, "/") {
		if comp == "" || comp == "." {
			continue
		}
		if comp != ".." || (initial == 0 && len(comps) == 0) || (len(comps) > 0 && comps[len(comps)-1] == "..") {
			comps = append(comps, comp)
		} else if len(comps) > 0 {
			comps = comps[:len(comps)-1]
		}
	}
	out := strings.Repeat("/", initial) + strings.Join(comps, "/")
	if out == "" {
		return "."
	}
	return out
}

// expandUser is PurePath.expanduser in Python 3.12.
func expandUser(p pyPath) (pyPath, error) {
	if p.root != "" || len(p.parts) == 0 || !strings.HasPrefix(p.parts[0], "~") {
		return p, nil
	}
	home := osPathExpandUser(p.parts[0])
	if strings.HasPrefix(home, "~") {
		return p, errs.New(errs.RuntimeError, "Could not determine home directory.")
	}
	expanded := parsePath(home)
	expanded.parts = append(expanded.parts, p.parts[1:]...)
	return expanded, nil
}

// osPathExpandUser is posixpath.expanduser for a single "~" or "~name"
// component. The account database is read by os/user, which without cgo
// parses /etc/passwd only (Python's pwd module asks NSS).
func osPathExpandUser(component string) string {
	var home string
	if component == "~" {
		if value, ok := os.LookupEnv("HOME"); ok {
			home = value
		} else {
			account, err := user.LookupId(strconv.Itoa(os.Getuid()))
			if err != nil {
				return component
			}
			home = account.HomeDir
		}
	} else {
		account, err := user.Lookup(component[1:])
		if err != nil {
			return component
		}
		home = account.HomeDir
	}
	home = strings.TrimRight(home, "/")
	if home == "" {
		return "/"
	}
	return home
}

func lexicalAbsolute(path string) (pyPath, error) {
	p, err := expandUser(parsePath(path))
	if err != nil {
		return p, err
	}
	if !p.isAbsolute() {
		return p, errs.Value("path must be absolute: %s", p)
	}
	return parsePath(normpath(p.String())), nil
}

// LexicalAbsolute ports security.lexical_absolute: expand "~", require an
// absolute path and normalise it lexically (posixpath.normpath, so exactly
// two leading slashes survive). It never touches the filesystem.
func LexicalAbsolute(path string) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	return p.String(), nil
}

func pathContains(root, path string) (bool, error) {
	r, err := lexicalAbsolute(root)
	if err != nil {
		return false, err
	}
	p, err := lexicalAbsolute(path)
	if err != nil {
		return false, err
	}
	return p.equal(r) || r.isParentOf(p), nil
}

// PathContains ports security.path_contains: path is root or lies below
// it, compared lexically.
func PathContains(root, path string) (bool, error) { return pathContains(root, path) }

// PathsOverlap ports security.paths_overlap.
func PathsOverlap(left, right string) (bool, error) {
	contains, err := pathContains(left, right)
	if err != nil || contains {
		return contains, err
	}
	return pathContains(right, left)
}

// pathComponents is security._components: "/" and every prefix of the
// lexically absolute path.
func pathComponents(path string) ([]string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return nil, err
	}
	current := pyPath{root: "/"}
	out := []string{current.String()}
	for _, part := range p.parts {
		current.parts = append(current.parts[:len(current.parts):len(current.parts)], part)
		out = append(out, current.String())
	}
	return out, nil
}
