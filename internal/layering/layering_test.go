// Package layering checks the package boundaries under internal/. Every
// package under internal/ declares in its package comment a line
//
//	Allowed internal imports: a, b, c.
//
// (or "none."). This test fails when a package imports something it did not
// declare, when a declared package does not exist, or when the declared
// graph has a cycle. Change the declaration deliberately, in the package's
// doc comment, when the dependency is really intended.
//
// Test files may additionally import their own package and, when runner is
// allowed, runner/runnertest.
package layering

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/flier268/homelab-backup/internal/"

var allowedLine = regexp.MustCompile(`(?m)^Allowed internal imports: (.*)\.\s*$`)

type pkgInfo struct {
	allowed     map[string]bool
	declared    bool
	imports     map[string]bool // from non-test files
	testImports map[string]bool
}

func loadPackages(t *testing.T) map[string]*pkgInfo {
	t.Helper()
	pkgs := map[string]*pkgInfo{}
	root := ".."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		rel = filepath.ToSlash(rel)
		if rel == "layering" {
			return nil
		}
		info := pkgs[rel]
		if info == nil {
			info = &pkgInfo{allowed: map[string]bool{}, imports: map[string]bool{}, testImports: map[string]bool{}}
			pkgs[rel] = info
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		if file.Doc != nil {
			if m := allowedLine.FindStringSubmatch(file.Doc.Text()); m != nil {
				info.declared = true
				for _, name := range strings.Split(m[1], ",") {
					if name = strings.TrimSpace(name); name != "" && name != "none" {
						info.allowed[name] = true
					}
				}
			}
		}
		target := info.imports
		if strings.HasSuffix(path, "_test.go") {
			target = info.testImports
		}
		for _, spec := range file.Imports {
			p, _ := strconv.Unquote(spec.Path.Value)
			if strings.HasPrefix(p, modulePrefix) {
				target[strings.TrimPrefix(p, modulePrefix)] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

func TestImportsMatchDeclarations(t *testing.T) {
	pkgs := loadPackages(t)
	if len(pkgs) < 20 {
		t.Fatalf("found only %d packages; is the test running from internal/layering?", len(pkgs))
	}
	names := make([]string, 0, len(pkgs))
	for name := range pkgs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		info := pkgs[name]
		if !info.declared {
			t.Errorf("internal/%s: package comment has no \"Allowed internal imports:\" line", name)
			continue
		}
		for dep := range info.allowed {
			if pkgs[dep] == nil {
				t.Errorf("internal/%s: declares unknown package %q", name, dep)
			}
		}
		for dep := range info.imports {
			if !info.allowed[dep] {
				t.Errorf("internal/%s imports internal/%s, which its package comment does not allow", name, dep)
			}
		}
		for dep := range info.testImports {
			ok := info.allowed[dep] || dep == name || (dep == "runner/runnertest" && info.allowed["runner"])
			if !ok {
				t.Errorf("internal/%s tests import internal/%s, which the package comment does not allow", name, dep)
			}
		}
	}
}

// The module root package only embeds the files backupctl install writes
// and serves (assets.go); internal/install and internal/web import it.
func TestOnlyInstallImportsTheEmbeddedAssets(t *testing.T) {
	const assets = "github.com/flier268/homelab-backup"
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			if p, _ := strconv.Unquote(spec.Path.Value); p == assets && !map[string]bool{"install": true, "web": true}[filepath.Base(filepath.Dir(path))] {
				t.Errorf("%s imports the embedded assets package; only internal/install and internal/web may", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeclaredGraphIsAcyclic(t *testing.T) {
	pkgs := loadPackages(t)
	const (
		unvisited = iota
		active
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(string)
	visit = func(name string) {
		switch state[name] {
		case active:
			t.Errorf("declared import cycle: %s -> %s", strings.Join(stack, " -> "), name)
			return
		case done:
			return
		}
		state[name] = active
		stack = append(stack, name)
		if info := pkgs[name]; info != nil {
			deps := make([]string, 0, len(info.allowed))
			for dep := range info.allowed {
				deps = append(deps, dep)
			}
			sort.Strings(deps)
			for _, dep := range deps {
				visit(dep)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
	}
	for name := range pkgs {
		visit(name)
	}
}
