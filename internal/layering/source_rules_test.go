package layering

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// sourceRules are conventions the compiler cannot check. allowed is the
// number of existing uses per file (relative to the repository root); a file
// above its number fails. Raise a number only when the use is intended.
var sourceRules = []struct {
	name, fix string
	tests     bool // applies to _test.go files instead of the other files
	match     func(ast.Node) bool
	allowed   map[string]int
}{
	{
		name: "direct stdout/stderr", fix: "print through stdio.Out / stdio.Err so tests can capture it",
		match: func(n ast.Node) bool {
			return selects(n, "os", "Stdout", "Stderr") || selects(n, "fmt", "Print", "Printf", "Println")
		},
		allowed: map[string]int{"internal/stdio/stdio.go": 2, "internal/runner/run.go": 2, "internal/restore/restore.go": 1},
	},
	{
		name: "process exit", fix: "return an internal/errs error so deferred cleanup runs",
		match: func(n ast.Node) bool {
			return selects(n, "os", "Exit") || selects(n, "log", "Fatal", "Fatalf", "Fatalln")
		},
		allowed: map[string]int{"cmd/backupctl/main.go": 2},
	},
	{
		name: "os/exec import", fix: "run commands through the package's var run runner.Func",
		match: func(n ast.Node) bool {
			spec, ok := n.(*ast.ImportSpec)
			return ok && spec.Path.Value == `"os/exec"`
		},
		allowed: map[string]int{
			"internal/actions/exec.go": 1, "internal/backup/run.go": 1, "internal/configops/age.go": 1,
			"internal/configops/command.go": 1, "internal/configops/terminal.go": 1, "internal/install/packages.go": 1,
			"internal/runner/run.go": 1, "internal/web/rcloneproc.go": 1, "internal/web/tasks/exec.go": 1,
			"internal/web/tasks/executor.go": 1,
		},
	},
	{
		name: "os.Geteuid call", fix: "use a package variable (var geteuid = os.Geteuid) so tests can simulate root",
		match: func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			return ok && selects(call.Fun, "os", "Geteuid")
		},
		allowed: map[string]int{"internal/configops/command.go": 1, "internal/security/atomic.go": 1, "internal/web/permissions.go": 1},
	},
	{
		name: "t.Parallel", fix: "tests swap package variables and stdio, so they must run one at a time", tests: true,
		match: func(n ast.Node) bool { return selects(n, "t", "Parallel") },
	},
	{
		name: "error text passed to writeError", fix: "use writeErrorFrom, which also sends the suggested fix",
		match: func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return false
			}
			name, ok := call.Fun.(*ast.Ident)
			return ok && name.Name == "writeError" && slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
				found := false
				ast.Inspect(arg, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					found = found || ok && sel.Sel.Name == "Error"
					return true
				})
				return found
			})
		},
		allowed: map[string]int{"internal/web/rclonewizard.go": 1},
	},
	{
		name: "error kind name", fix: "a kind name is only for BACKUPCTL_FAILURE_TYPE and BACKUPCTL_DEBUG=1, never for messages",
		match: func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return false
			}
			name, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || name.Sel.Name != "Name" {
				return false
			}
			kind, ok := name.X.(*ast.CallExpr)
			return ok && selects(kind.Fun, "errs", "KindOf")
		},
		allowed: map[string]int{"internal/cli/cli.go": 1, "internal/actions/actions.go": 1},
	},
	{
		name: "error formatted without %w", fix: "wrap with %w so errs.Remediation still finds the suggested fix",
		match: flattensError,
		allowed: map[string]int{
			"internal/alerting/custom.go": 4, "internal/alerting/webhook.go": 2, "internal/backupstate/backupstate.go": 3,
			"internal/config/yaml.go": 6, "internal/inventory/inventory.go": 4, "internal/manifest/compose.go": 1,
			"internal/manifest/manifest.go": 2, "internal/restore/restore.go": 2, "internal/runner/docker.go": 1,
			"internal/schedule/schedule.go": 1, "internal/storage/docker.go": 1, "internal/web/auth/factors.go": 2,
			"internal/web/auth/password.go": 2, "internal/web/notifications.go": 1, "internal/web/rcloneproc.go": 1,
			"internal/web/rclonewizard.go": 3, "internal/web/schedules.go": 2, "internal/web/settings.go": 2,
			"internal/web/snapshots.go": 1, "internal/web/storage.go": 2, "internal/web/tasks/store.go": 1,
		},
	},
	{
		name: "Chinese text in Go", fix: "Go code, comments and CLI messages are English; web UI text belongs in web/",
		match: func(n ast.Node) bool {
			text := ""
			switch n := n.(type) {
			case *ast.BasicLit:
				text = n.Value
			case *ast.Comment:
				text = n.Text
			}
			return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
		},
		allowed: map[string]int{"internal/web/api_mfa.go": 1},
	},
}

func selects(n ast.Node, pkg string, names ...string) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg && slices.Contains(names, sel.Sel.Name)
}

var verb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)

// flattensError reports an Errorf, Invalidf or Failedf call that formats a
// variable named err (or ...Err), or its Error(), with a verb other than %w.
func flattensError(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !slices.Contains([]string{"Errorf", "Invalidf", "Failedf"}, sel.Sel.Name) {
		return false
	}
	if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "fmt" && x.Name != "errs" {
		return false
	}
	for i, arg := range call.Args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		format, _ := strconv.Unquote(lit.Value)
		verbs := slices.DeleteFunc(verb.FindAllString(format, -1), func(v string) bool { return v == "%%" })
		for j, value := range call.Args[i+1:] {
			if c, ok := value.(*ast.CallExpr); ok {
				if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Error" {
					value = s.X
				}
			}
			id, ok := value.(*ast.Ident)
			if ok && (id.Name == "err" || strings.HasSuffix(id.Name, "Err")) && j < len(verbs) && verbs[j] != "%w" {
				return true
			}
		}
		return false
	}
	return false
}

// The web server's output goes to its own logger; only the commands in
// command.go talk to a terminal.
func TestWebHandlersDoNotPrint(t *testing.T) {
	files, err := filepath.Glob("../web/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no internal/web files: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") || filepath.Base(path) == "command.go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			if spec.Path.Value == strconv.Quote(modulePrefix+"stdio") {
				t.Errorf("%s imports stdio; log through the server's logger", path)
			}
		}
	}
}

func TestSourceRules(t *testing.T) {
	counts := make([]map[string]int, len(sourceRules))
	lines := make([]map[string][]string, len(sourceRules))
	for i := range sourceRules {
		counts[i], lines[i] = map[string]int{}, map[string][]string{}
	}
	for _, root := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join("../..", root), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel("../..", path)
			visit := func(n ast.Node) bool {
				for i, rule := range sourceRules {
					if n != nil && rule.tests == strings.HasSuffix(path, "_test.go") && rule.match(n) {
						counts[i][rel]++
						lines[i][rel] = append(lines[i][rel], strconv.Itoa(fset.Position(n.Pos()).Line))
					}
				}
				return true
			}
			// file.Comments has every comment; the tree only the attached ones.
			ast.Inspect(file, func(n ast.Node) bool {
				_, comment := n.(*ast.CommentGroup)
				return !comment && visit(n)
			})
			for _, group := range file.Comments {
				for _, c := range group.List {
					visit(c)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, rule := range sourceRules {
		for _, file := range slices.Sorted(maps.Keys(counts[i])) {
			if n := counts[i][file]; n > rule.allowed[file] {
				t.Errorf("%s: %s at line %s (%d, allowed %d): %s", file, rule.name, strings.Join(lines[i][file], ", "), n, rule.allowed[file], rule.fix)
			}
		}
		for file, n := range rule.allowed {
			if counts[i][file] < n {
				t.Errorf("%s: %s: only %d left; lower the allowed number from %d", file, rule.name, counts[i][file], n)
			}
		}
	}
}
