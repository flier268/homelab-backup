package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// Helpers.

func currentUser(t *testing.T) *user.User {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func withUser(t *testing.T, items []map[string]any) []any {
	name := currentUser(t).Username
	out := make([]any, 0, len(items))
	for _, item := range items {
		action := map[string]any{"run_as": name}
		for k, v := range item {
			action[k] = v
		}
		out = append(out, action)
	}
	return out
}

// legacyManifest is BeforeActionTests.manifest: flat (legacy) actions.
func legacyManifest(t *testing.T, before ...map[string]any) types.ServiceManifest {
	return types.ServiceManifest{
		"service": "demo",
		"_dir":    "/srv/stacks/demo",
		"actions": map[string]any{"before": withUser(t, before)},
	}
}

// nestedManifest is test_skip_if_not_running.demo.
func nestedManifest(t *testing.T, before ...map[string]any) types.ServiceManifest {
	return types.ServiceManifest{
		"service": "demo",
		"_dir":    "/srv/stacks/demo",
		"actions": map[string]any{"backup": map[string]any{"before": withUser(t, before)}},
	}
}

type actionCall struct {
	name, operation, phase string
	extraEnv               map[string]string
}

// fakeRunAction replaces _run_action; fail decides the error per action.
func fakeRunAction(t *testing.T, fail func(name string) error) *[]actionCall {
	calls := &[]actionCall{}
	previous := runAction
	runAction = func(action map[string]any, _ types.ServiceManifest, operation, phase string, extraEnv map[string]string) error {
		name := action["name"].(string)
		*calls = append(*calls, actionCall{name, operation, phase, extraEnv})
		if fail != nil {
			return fail(name)
		}
		return nil
	}
	t.Cleanup(func() { runAction = previous })
	return calls
}

func captureOutput(t *testing.T) (out, errOut *bytes.Buffer) {
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	t.Cleanup(stdio.Swap(out, errOut))
	return out, errOut
}

func names(calls []actionCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.name)
	}
	return out
}

// Ports of tests/test_actions.py (BeforeActionTests). The first case,
// test_numeric_uid_gid_does_not_require_passwd_entry, tests identity only
// and is ported in internal/identity.

func TestActionsRunInManifestOrder(t *testing.T) {
	calls := fakeRunAction(t, nil)
	failures, err := RunBeforeActions(legacyManifest(t,
		map[string]any{"name": "one", "command": []any{"one"}},
		map[string]any{"name": "two", "command": []any{"two"}},
	))
	if err != nil || len(failures) != 0 {
		t.Fatal(failures, err)
	}
	if got := names(*calls); !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatal(got)
	}
}

func TestFinallyActionsUseTheSameRunner(t *testing.T) {
	calls := fakeRunAction(t, nil)
	m := legacyManifest(t)
	m["actions"].(map[string]any)["finally"] = []any{
		map[string]any{"name": "resume", "command": []any{"resume"}, "run_as": "root"},
	}
	failures, err := RunFinallyActions(m)
	if err != nil || len(failures) != 0 {
		t.Fatal(failures, err)
	}
	want := []actionCall{{"resume", "backup", "finally", nil}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatal(*calls)
	}
}

func TestFailureActionsReceiveSanitizedFailureEnvironment(t *testing.T) {
	calls := fakeRunAction(t, nil)
	m := legacyManifest(t)
	m["actions"].(map[string]any)["on_failure"] = []any{
		map[string]any{"name": "notify", "command": []any{"notify"}, "run_as": "root"},
	}
	failures, err := RunFailureActions(m, errs.Runtime("disk\x00 full"), "staging")
	if err != nil || len(failures) != 0 {
		t.Fatal(failures, err)
	}
	want := map[string]string{
		"BACKUPCTL_FAILURE_PHASE":     "staging",
		"BACKUPCTL_FAILURE_TYPE":      "RuntimeError",
		"BACKUPCTL_FAILURE_REASON":    "disk full",
		"BACKUPCTL_FAILURE_SERVICE":   "demo",
		"BACKUPCTL_FAILURE_SECONDARY": "",
	}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0].extraEnv, want) || (*calls)[0].phase != "on_failure" {
		t.Fatal(*calls)
	}
}

func TestEmptyLegacyConsistencyHooksAreDeprecated(t *testing.T) {
	m := types.ServiceManifest{
		"service":     "demo",
		"consistency": map[string]any{"mode": "hooks", "before": []any{}, "after": []any{}},
	}
	want := []string{"consistency.before/after are deprecated; migrate to actions.backup.before/finally scripts"}
	if got := LegacyActionMessages(m); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestOptionalFailureIsRecordedAndLaterActionsContinue(t *testing.T) {
	calls := fakeRunAction(t, func(name string) error {
		if name == "optional" {
			return errs.Runtime("unavailable")
		}
		return nil
	})
	_, errOut := captureOutput(t)
	failures, err := RunBeforeActions(legacyManifest(t,
		map[string]any{"name": "optional", "command": []any{"one"}, "required": false},
		map[string]any{"name": "later", "command": []any{"two"}},
	))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(*calls); !reflect.DeepEqual(got, []string{"optional", "later"}) {
		t.Fatal(got)
	}
	if want := []Failure{{"before", "optional", "failed"}}; !reflect.DeepEqual(failures, want) {
		t.Fatal(failures)
	}
	if got := errOut.String(); strings.Count(got, "WARNING:") != 1 || strings.Contains(got, "ERROR:") {
		t.Fatal(got)
	}
}

func TestRequiredFailureAborts(t *testing.T) {
	failure := &runner.CommandError{Cmd: []string{"save"}, ReturnCode: 1}
	fakeRunAction(t, func(string) error { return failure })
	_, err := RunBeforeActions(legacyManifest(t, map[string]any{"name": "save", "command": []any{"save"}}))
	if ce, ok := runner.AsCommandError(err); !ok || ce != failure {
		t.Fatal(err)
	}
}

var errNotStarted = errors.New("not started")

// recordStart replaces Popen: it records the command and, unless start is
// set, refuses to run it.
func recordStart(t *testing.T, start bool) **exec.Cmd {
	var got *exec.Cmd
	previous := startProcess
	startProcess = func(cmd *exec.Cmd) error {
		got = cmd
		if start {
			return previous(cmd)
		}
		return errNotStarted
	}
	t.Cleanup(func() { startProcess = previous })
	return &got
}

func fakeIdentity(t *testing.T, credential *syscall.Credential) {
	previous := subprocessIdentity
	subprocessIdentity = func(any) (*syscall.Credential, error) { return credential, nil }
	t.Cleanup(func() { subprocessIdentity = previous })
}

func TestRunnerUsesArgvFixedEnvironmentAndProcessGroup(t *testing.T) {
	captureOutput(t)
	started := recordStart(t, false)
	fakeIdentity(t, &syscall.Credential{Uid: 123, Gid: 456, Groups: []uint32{}})
	u := currentUser(t)
	action := map[string]any{"name": "save", "command": []any{"env", "world"}, "timeout": 8, "run_as": u.Username}
	err := runOneAction(action, legacyManifest(t), "backup", "before", nil)
	if !errors.Is(err, errNotStarted) {
		t.Fatal(err)
	}
	cmd := *started
	if want := []string{"/usr/bin/env", "world"}; cmd.Path != want[0] || !reflect.DeepEqual(cmd.Args, want) {
		t.Fatal(cmd.Path, cmd.Args)
	}
	if cmd.Dir != "/srv/stacks/demo" || cmd.Stdin != os.Stdin {
		t.Fatal(cmd.Dir, cmd.Stdin)
	}
	wantEnv := []string{
		"HOME=" + u.HomeDir, "LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"BACKUPCTL_OPERATION=backup", "BACKUPCTL_ACTION_PHASE=before", "BACKUPCTL_SERVICE=demo",
	}
	if !reflect.DeepEqual(cmd.Env, wantEnv) {
		t.Fatal(cmd.Env)
	}
	attr := cmd.SysProcAttr
	if !attr.Setsid || attr.Setpgid || attr.Noctty || attr.Foreground {
		t.Fatalf("%+v", attr)
	}
	cred := attr.Credential
	if cred == nil || cred.Uid != 123 || cred.Gid != 456 || cred.Groups == nil || len(cred.Groups) != 0 || cred.NoSetGroups {
		t.Fatalf("%+v", cred)
	}
}

func TestInlineScriptUsesBashWithoutLoggingScriptBody(t *testing.T) {
	out, errOut := captureOutput(t)
	started := recordStart(t, true)
	dir := t.TempDir()
	m := legacyManifest(t)
	m["_dir"] = dir
	action := map[string]any{"name": "dump", "script": ": secret-value", "timeout": 9, "run_as": currentUser(t).Username}
	if err := runOneAction(action, m, "restore", "after", nil); err != nil {
		t.Fatal(err)
	}
	bash := "/bin/bash"
	if os.Geteuid() == 0 {
		// Root runs the validated canonical bash (/usr/bin/bash on merged-usr).
		canonical, err := filepath.EvalSymlinks(bash)
		if err != nil {
			t.Fatal(err)
		}
		bash = canonical
	}
	if want := []string{bash, "-euo", "pipefail", "-c", ": secret-value"}; !reflect.DeepEqual((*started).Args, want) {
		t.Fatal((*started).Args)
	}
	all := out.String() + errOut.String()
	if strings.Contains(all, "secret-value") || !strings.Contains(out.String(), "restore.after") {
		t.Fatal(all)
	}
	if !strings.HasPrefix(out.String(), "+ [restore.after 'dump' as ") ||
		!strings.HasSuffix(out.String(), "] /bin/bash -euo pipefail -c <inline script>\n") {
		t.Fatal(out.String())
	}
}

func TestRootInlineBashUsesValidatedCanonicalExecutable(t *testing.T) {
	canonical, err := filepath.EvalSymlinks("/bin/bash")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ActionExecutable([]string{"/bin/bash"}, "root")
	if err != nil || got != canonical {
		t.Fatalf("%q %v, want %q", got, err, canonical)
	}
	// Only exactly /bin/bash is resolved; any other root executable is
	// validated as written.
	if got, err := ActionExecutable([]string{"bash"}, "root"); err != nil || got != "/usr/bin/bash" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestInlineScriptFailureRedactsScriptFromCommandError(t *testing.T) {
	out, errOut := captureOutput(t)
	dir := t.TempDir()
	m := legacyManifest(t)
	m["_dir"] = dir
	action := map[string]any{"name": "dump", "script": "token=secret-value; echo failed >&2; false", "run_as": currentUser(t).Username}
	err := runOneAction(action, m, "backup", "before", nil)
	ce, ok := runner.AsCommandError(err)
	if !ok {
		t.Fatal(err)
	}
	rendered := strings.Join(ce.Cmd, " ")
	if strings.Contains(rendered, "secret-value") || !strings.Contains(rendered, "<inline script>") {
		t.Fatal(rendered)
	}
	if ce.ReturnCode != 1 || ce.Cwd != dir || ce.Stderr != "failed\n" || ce.Cmd[0] != "/bin/bash" {
		t.Fatalf("%+v", ce)
	}
	// The output of a failed action is in the error, not echoed.
	if strings.Contains(out.String()+errOut.String(), "failed") {
		t.Fatal(out.String(), errOut.String())
	}
}

func TestNestedRestoreActionsAreSelectedByOperationAndPhase(t *testing.T) {
	calls := fakeRunAction(t, nil)
	m := legacyManifest(t)
	m["actions"] = map[string]any{
		"backup":  map[string]any{"before": []any{map[string]any{"name": "backup", "command": []any{"backup"}, "run_as": "root"}}},
		"restore": map[string]any{"after": []any{map[string]any{"name": "restore", "command": []any{"restore"}, "run_as": "root"}}},
	}
	if _, err := RunActions(m, "restore", "after", nil); err != nil {
		t.Fatal(err)
	}
	if want := []actionCall{{"restore", "restore", "after", nil}}; !reflect.DeepEqual(*calls, want) {
		t.Fatal(*calls)
	}
}

func TestRelativeExecutableIsRejected(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "scripts", "save")
	if err := os.Mkdir(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if got, err := ActionExecutable([]string{"./scripts/save"}, currentUser(t).Username); got != "" || err != nil {
		t.Fatal(got, err)
	}
}

// test_timeout_terminates_the_process_group is ported with real processes
// in process_test.go (TestTimeoutTerminatesTheProcessGroup).

func TestRootActionRejectsSymlinkAndWritableExecutable(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(executable, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(executable, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{executable, link} {
		if got, err := validateRootExecutable(path); got != "" || err != nil {
			t.Fatal(path, got, err)
		}
	}
}

// Further cases for action_executable, policy and failure_environment.

func TestRootExecutableChecks(t *testing.T) {
	if got, err := validateRootExecutable("/usr/bin/env"); got != "/usr/bin/env" || err != nil {
		t.Fatal(got, err)
	}
	if got, err := validateRootExecutable("/usr/bin/no-such-tool"); got != "" || err != nil {
		t.Fatal(got, err)
	}
	// Only a missing file means "not found"; other lstat errors surface.
	if _, err := validateRootExecutable("/usr/bin/env/x"); !errs.Is(err, errs.NotADirectoryError) {
		t.Fatal(err)
	}
	// A file under a directory not owned by root is refused.
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool")
	if err := os.WriteFile(tool, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		// As root t.TempDir() is root-owned; give it to nobody for this check.
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ActionExecutable([]string{tool}, "root"); got != "" || err != nil {
		t.Fatal(got, err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	// For another user any regular, non-symlink file will do.
	if got, err := ActionExecutable([]string{dir + "/./tool"}, currentUser(t).Username); got != tool || err != nil {
		t.Fatal(got, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(tool, link); err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{{link}, {dir}, {"no-such-tool-anywhere"}} {
		if got, err := ActionExecutable(command, currentUser(t).Username); got != "" || err != nil {
			t.Fatal(command, got, err)
		}
	}
	if _, err := ActionExecutable([]string{"env"}, "Bad User"); !errs.Is(err, errs.ValueError) {
		t.Fatal(err)
	}
}

func TestPurePath(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/env": "/usr/bin/env", "/usr//bin/./env/": "/usr/bin/env",
		"/a/../b": "/a/../b", "//bin/bash": "//bin/bash", "///bin/bash": "/bin/bash",
	} {
		if got := purePath(in); got != want {
			t.Errorf("purePath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"/usr/bin": "/usr", "/usr": "/", "/": "/", "//bin": "//", "/a/..": "/a"} {
		if got := parent(in); got != want {
			t.Errorf("parent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMissingExecutableIsReportedWithoutScript(t *testing.T) {
	out, _ := captureOutput(t)
	action := map[string]any{"name": "x", "command": []any{"no-such-tool-anywhere", "secret"}, "run_as": currentUser(t).Username}
	err := runOneAction(action, legacyManifest(t), "backup", "before", nil)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "no-such-tool-anywhere") || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatal(out.String()) // nothing is echoed before the check
	}
}

func TestOptionalCommandFailureIsReportedAndRecorded(t *testing.T) {
	fakeRunAction(t, func(name string) error {
		switch name {
		case "bad":
			return &runner.CommandError{Cmd: []string{"/usr/bin/x"}, ReturnCode: 4, Stderr: "went wrong\n"}
		case "slow":
			return &ActionTimeoutError{Name: "slow", Timeout: 3}
		}
		return nil
	})
	_, errOut := captureOutput(t)
	m := nestedManifest(t,
		map[string]any{"name": "bad", "command": []any{"x"}, "required": false},
		map[string]any{"name": "slow", "command": []any{"x"}, "required": false},
	)
	failures, err := RunBeforeActions(m)
	if err != nil {
		t.Fatal(err)
	}
	want := []Failure{{"before", "bad", "failed"}, {"before", "slow", "timeout"}}
	if !reflect.DeepEqual(failures, want) {
		t.Fatal(failures)
	}
	got := errOut.String()
	// _print_command_failure gives two ERROR lines, then one WARNING per action.
	if strings.Count(got, "\nERROR:")+boolInt(strings.HasPrefix(got, "ERROR:")) != 2 || strings.Count(got, "WARNING:") != 2 {
		t.Fatal(got)
	}
	if !strings.Contains(got, "WARNING: optional before action 'slow' timeout: action 'slow' timed out after 3 seconds") {
		t.Fatal(got)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestOptionalActionDoesNotSwallowSystemExit(t *testing.T) {
	fakeRunAction(t, func(string) error { return errs.Exit(3) })
	_, err := RunBeforeActions(nestedManifest(t, map[string]any{"name": "x", "command": []any{"x"}, "required": false}))
	if !errs.Is(err, errs.SystemExit) {
		t.Fatal(err)
	}
}

func TestFailureEnvironmentReasonAndSecondary(t *testing.T) {
	m := types.ServiceManifest{"service": "demo"}
	err := errs.AddNote(errs.AddNote(errs.Value("line one\r\nline two\n\nlast\n"), "a"), "b")
	env := FailureEnvironment(m, err, "restic")
	if env["BACKUPCTL_FAILURE_REASON"] != "line one line two  last" || env["BACKUPCTL_FAILURE_SECONDARY"] != "a | b" ||
		env["BACKUPCTL_FAILURE_TYPE"] != "ValueError" || env["BACKUPCTL_FAILURE_PHASE"] != "restic" {
		t.Fatal(env)
	}
	long := FailureEnvironment(m, errs.Runtime("%s", strings.Repeat("é", 5000)), "x")
	if got := long["BACKUPCTL_FAILURE_REASON"]; got != strings.Repeat("é", 4096) {
		t.Fatal(len(got))
	}
	if env := FailureEnvironment(m, &ActionTimeoutError{Name: "slow", Timeout: 1}, "staging"); env["BACKUPCTL_FAILURE_TYPE"] != "ActionTimeoutError" ||
		env["BACKUPCTL_FAILURE_REASON"] != "action 'slow' timed out after 1 seconds" {
		t.Fatal(env)
	}
	if env := FailureEnvironment(m, &runner.CommandError{ReturnCode: 7}, "staging"); env["BACKUPCTL_FAILURE_TYPE"] != "CommandError" {
		t.Fatal(env)
	}
}

func TestLegacyActionsSelection(t *testing.T) {
	m := legacyManifest(t, map[string]any{"name": "one", "command": []any{"one"}})
	m["actions"].(map[string]any)["after"] = []any{map[string]any{"name": "ignored"}}
	if ActionStyle(m) != "legacy" || len(ActionEntries(m, "backup", "before")) != 1 ||
		len(ActionEntries(m, "backup", "after")) != 0 || len(ActionEntries(m, "restore", "before")) != 0 {
		t.Fatal(m)
	}
	want := []string{"legacy flat actions are deprecated; migrate to actions.backup"}
	if got := LegacyActionMessages(m); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	_, errOut := captureOutput(t)
	WarnLegacyActions(m)
	if errOut.String() != "WARNING: demo: "+want[0]+"\n" {
		t.Fatal(errOut.String())
	}
	if got := LegacyActionMessages(types.ServiceManifest{"actions": map[string]any{"backup": nil}}); got != nil {
		t.Fatal(got)
	}
}

// Ports of tests/test_skip_if_not_running.py (SkipIfNotRunningTests). The
// ManifestSchemaTests cases validate backup.yaml and belong to the manifest
// package.

// dockerState answers docker inspect for the named containers; others are
// missing.
func dockerState(t *testing.T, states map[string]string) *runnertest.Fake {
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		name := argv[len(argv)-1]
		state, ok := states[name]
		if !ok {
			return runner.Result{}, &runner.CommandError{Cmd: argv, ReturnCode: 1, Stderr: "No such container"}
		}
		return runner.Result{Stdout: state + "\n"}, nil
	}
	return fake
}

func runSkip(t *testing.T, states map[string]string, before ...map[string]any) ([]string, []Failure, string) {
	dockerState(t, states)
	calls := fakeRunAction(t, nil)
	_, errOut := captureOutput(t)
	failures, err := RunBeforeActions(nestedManifest(t, before...))
	if err != nil {
		t.Fatal(err)
	}
	return names(*calls), failures, errOut.String()
}

func TestRunningContainerRunsAction(t *testing.T) {
	ran, failures, _ := runSkip(t, map[string]string{"db": "true"},
		map[string]any{"name": "dump", "command": []any{"dump"}, "skip_if_not_running": "db"})
	if !reflect.DeepEqual(ran, []string{"dump"}) || len(failures) != 0 {
		t.Fatal(ran, failures)
	}
}

func TestStoppedOrMissingContainerSkipsRequiredActionWithWarning(t *testing.T) {
	for _, states := range []map[string]string{{"db": "false"}, {}} {
		ran, failures, errText := runSkip(t, states,
			map[string]any{"name": "dump", "command": []any{"dump"}, "required": true, "skip_if_not_running": "db"},
			map[string]any{"name": "other", "command": []any{"other"}},
		)
		if !reflect.DeepEqual(ran, []string{"other"}) {
			t.Fatal(states, ran)
		}
		if want := []Failure{{"before", "dump", "failed"}}; !reflect.DeepEqual(failures, want) {
			t.Fatal(failures)
		}
		if !strings.Contains(errText, "WARNING: skipping before action 'dump'") || !strings.Contains(errText, "db") ||
			strings.Count(errText, "WARNING:") != 1 {
			t.Fatal(errText)
		}
	}
}

func TestListRequiresEveryContainerRunning(t *testing.T) {
	fake := dockerState(t, map[string]string{"app": "true", "db": "false"})
	fakeRunAction(t, nil)
	_, errOut := captureOutput(t)
	m := nestedManifest(t, map[string]any{"name": "dump", "command": []any{"dump"}, "skip_if_not_running": []any{"app", "db"}})
	failures, err := RunBeforeActions(m)
	if err != nil || len(failures) != 1 {
		t.Fatal(failures, err)
	}
	if !strings.Contains(errOut.String(), "container not running: db") {
		t.Fatal(errOut.String())
	}
	want := [][]string{
		{"docker", "inspect", "--type", "container", "--format", "{{.State.Running}}", "app"},
		{"docker", "inspect", "--type", "container", "--format", "{{.State.Running}}", "db"},
	}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatal(fake.Argvs())
	}
	if opts := fake.Calls[0].Opts; !reflect.DeepEqual(opts, runner.Options{Capture: true}) {
		t.Fatalf("%+v", opts)
	}
}

func containerState(t *testing.T, result runner.Result, err error) (running, known bool) {
	fake := runnertest.Install(t, &run)
	fake.Push(result, err)
	running, known, failure := containerRunning("db")
	if failure != nil {
		t.Fatal(failure)
	}
	return running, known
}

func TestInspectTrueAndFalseAreCertain(t *testing.T) {
	if running, known := containerState(t, runner.Result{Stdout: "true\n"}, nil); !running || !known {
		t.Fatal(running, known)
	}
	if running, known := containerState(t, runner.Result{Stdout: "false\n"}, nil); running || !known {
		t.Fatal(running, known)
	}
}

func TestMissingContainerIsCertainlyNotRunning(t *testing.T) {
	for _, ce := range []*runner.CommandError{
		{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "Error: No such container: db"},
		{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "error: no such object: db"},
		{Cmd: []string{"docker"}, ReturnCode: 1, Stdout: "Error: No Such Object: db"},
	} {
		if running, known := containerState(t, runner.Result{}, ce); running || !known {
			t.Fatal(ce, running, known)
		}
	}
}

func TestUnknownContainerStateIsNotFalse(t *testing.T) {
	cases := []struct {
		result runner.Result
		err    error
	}{
		{err: errs.OSErrorFor(syscall.ENOENT, "docker")},
		{err: errs.OSErrorFor(syscall.EACCES, "docker.sock")},
		{err: &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1,
			Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"}},
		{err: &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "permission denied while trying to connect"}},
		{result: runner.Result{Stdout: "<no value>\n"}},
		{result: runner.Result{Stdout: ""}},
	}
	for _, c := range cases {
		if _, known := containerState(t, c.result, c.err); known {
			t.Fatal(c)
		}
	}
	// Errors that are neither CommandError nor OSError propagate.
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, errs.Value("boom"))
	if _, _, err := containerRunning("db"); !errs.Is(err, errs.ValueError) {
		t.Fatal(err)
	}
}

func TestUnknownStateRunsActionWithWarning(t *testing.T) {
	for _, failure := range []error{
		errs.OSErrorFor(syscall.ENOENT, "docker"),
		&runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "daemon unreachable"},
	} {
		fake := runnertest.Install(t, &run)
		fake.Push(runner.Result{}, failure)
		calls := fakeRunAction(t, nil)
		_, errOut := captureOutput(t)
		failures, err := RunBeforeActions(nestedManifest(t,
			map[string]any{"name": "dump", "command": []any{"dump"}, "skip_if_not_running": "db"}))
		if err != nil || len(failures) != 0 || !reflect.DeepEqual(names(*calls), []string{"dump"}) {
			t.Fatal(failures, err, *calls)
		}
		if got := errOut.String(); !strings.Contains(got, "WARNING: could not determine") || strings.Contains(got, "skipping") {
			t.Fatal(got)
		}
	}
}

func TestUnknownStateLetsRequiredActionFailureSurface(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, errs.New(errs.OSError, "docker"))
	fakeRunAction(t, func(string) error { return errs.Runtime("dump failed") })
	captureOutput(t)
	_, err := RunBeforeActions(nestedManifest(t,
		map[string]any{"name": "dump", "command": []any{"dump"}, "skip_if_not_running": "db"}))
	if err == nil || err.Error() != "dump failed" {
		t.Fatal(err)
	}
}

func TestActionsWithoutFieldNeverQueryDocker(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fakeRunAction(t, nil)
	if _, err := RunBeforeActions(nestedManifest(t, map[string]any{"name": "x", "command": []any{"x"}})); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestSkippedActionDowngradesButDoesNotFailBackup(t *testing.T) {
	// The record must keep the inventory's optional_action_failures shape.
	data, err := json.Marshal(Failure{Phase: "before", Name: "dump", Result: "failed"})
	if err != nil || string(data) != `{"phase":"before","name":"dump","result":"failed"}` {
		t.Fatal(string(data), err)
	}
}
