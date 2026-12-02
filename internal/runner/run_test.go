package runner

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

func capture(t *testing.T) (out, errOut *bytes.Buffer) {
	t.Helper()
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	t.Cleanup(stdio.Swap(out, errOut))
	return out, errOut
}

func TestRunDefaultEchoesAndReplaysOutputOnSuccess(t *testing.T) {
	out, errOut := capture(t)
	result, err := Run([]string{"sh", "-c", "printf 'out\\n'; printf err >&2"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "+ sh -c 'printf '\"'\"'out\\n'\"'\"'; printf err >&2'\nout\n"; out.String() != want {
		t.Fatalf("stdout %q, want %q", out.String(), want)
	}
	if errOut.String() != "err" {
		t.Fatalf("stderr %q", errOut.String())
	}
	if result.Stdout != "out\n" || result.Stderr != "err" || result.ReturnCode != 0 {
		t.Fatalf("result %+v", result)
	}
}

func TestRunCaptureDoesNotReplay(t *testing.T) {
	out, errOut := capture(t)
	result, err := Run([]string{"sh", "-c", "echo hi; echo bad >&2"}, Options{Capture: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "+ sh -c 'echo hi; echo bad >&2'\n" || errOut.Len() != 0 {
		t.Fatalf("unexpected output %q %q", out.String(), errOut.String())
	}
	if result.Stdout != "hi\n" || result.Stderr != "bad\n" {
		t.Fatalf("result %+v", result)
	}
}

func TestRunQuietSkipsEcho(t *testing.T) {
	out, _ := capture(t)
	if _, err := Run([]string{"true"}, Options{Quiet: true, Capture: true}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("quiet run printed %q", out.String())
	}
}

func TestRunFailureReturnsCommandError(t *testing.T) {
	out, errOut := capture(t)
	dir := t.TempDir()
	_, err := Run([]string{"sh", "-c", "echo partial; echo broken >&2; exit 3"}, Options{Dir: dir})
	ce, ok := AsCommandError(err)
	if !ok {
		t.Fatalf("got %T %v", err, err)
	}
	if ce.ReturnCode != 3 || ce.Cwd != dir || ce.Stdout != "partial\n" || ce.Stderr != "broken\n" {
		t.Fatalf("command error %+v", ce)
	}
	if !reflect.DeepEqual(ce.Cmd, []string{"sh", "-c", "echo partial; echo broken >&2; exit 3"}) {
		t.Fatalf("cmd %q", ce.Cmd)
	}
	if err.Error() != "command failed with exit code 3" {
		t.Fatalf("message %q", err.Error())
	}
	if !errs.Is(err, errs.RuntimeError) || errs.KindOf(err).Name() != "CommandError" {
		t.Fatal("CommandError must be a RuntimeError")
	}
	// Captured output is not replayed after a failure.
	if out.String() != "+ sh -c 'echo partial; echo broken >&2; exit 3'\n" || errOut.Len() != 0 {
		t.Fatalf("failure replayed output: %q %q", out.String(), errOut.String())
	}
}

func TestRunNoCheckReturnsStatus(t *testing.T) {
	capture(t)
	result, err := Run([]string{"sh", "-c", "exit 4"}, Options{NoCheck: true})
	if err != nil || result.ReturnCode != 4 {
		t.Fatalf("result %+v err %v", result, err)
	}
	result, err = Run([]string{"sh", "-c", "echo x; exit 5"}, Options{NoCheck: true, Capture: true})
	if err != nil || result.ReturnCode != 5 || result.Stdout != "x\n" {
		t.Fatalf("result %+v err %v", result, err)
	}
}

func TestRunSignalReturnCodeIsNegative(t *testing.T) {
	capture(t)
	result, err := Run([]string{"sh", "-c", "kill -9 $$"}, Options{NoCheck: true, Capture: true})
	if err != nil || result.ReturnCode != -9 {
		t.Fatalf("result %+v err %v", result, err)
	}
	_, err = Run([]string{"sh", "-c", "kill -15 $$"}, Options{})
	if ce, ok := AsCommandError(err); !ok || ce.ReturnCode != -15 {
		t.Fatalf("err %v", err)
	}
}

func TestRunUniversalNewlines(t *testing.T) {
	capture(t)
	result, err := Run([]string{"printf", `a\r\nb\rc\n`}, Options{Capture: true})
	if err != nil || result.Stdout != "a\nb\nc\n" {
		t.Fatalf("stdout %q err %v", result.Stdout, err)
	}
}

func TestRunStartFailuresAreOSErrors(t *testing.T) {
	out, _ := capture(t)
	_, err := Run([]string{"homelab-backup-no-such-tool"}, Options{})
	if errs.KindOf(err) != errs.FileNotFoundError ||
		err.Error() != "[Errno 2] No such file or directory: 'homelab-backup-no-such-tool'" {
		t.Fatalf("got %s %q", errs.KindOf(err).Name(), err)
	}
	if _, ok := AsCommandError(err); ok {
		t.Fatal("start failure must not be a CommandError")
	}
	if out.String() != "+ homelab-backup-no-such-tool\n" {
		t.Fatalf("echo line missing: %q", out.String())
	}

	_, err = Run([]string{"/nonexistent/tool"}, Options{})
	if errs.KindOf(err) != errs.FileNotFoundError || err.Error() != "[Errno 2] No such file or directory: '/nonexistent/tool'" {
		t.Fatalf("got %q", err)
	}

	missing := filepath.Join(t.TempDir(), "gone")
	_, err = Run([]string{"true"}, Options{Dir: missing})
	if errs.KindOf(err) != errs.FileNotFoundError || err.Error() != fmt.Sprintf("[Errno 2] No such file or directory: '%s'", missing) {
		t.Fatalf("got %q", err)
	}

	if os.Geteuid() != 0 { // root may execute anything with an x bit only
		plain := filepath.Join(t.TempDir(), "plain")
		if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = Run([]string{plain}, Options{})
		if errs.KindOf(err) != errs.PermissionError || err.Error() != fmt.Sprintf("[Errno 13] Permission denied: '%s'", plain) {
			t.Fatalf("got %s %q", errs.KindOf(err).Name(), err)
		}
	}
}

func TestRunEnvIsCompleteAndUsedForLookup(t *testing.T) {
	capture(t)
	bin := t.TempDir()
	script := filepath.Join(bin, "fake-tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nenv | sort\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := Run([]string{"fake-tool"}, Options{Capture: true, Env: map[string]string{
		"PATH": bin + ":/usr/bin:/bin", "ONLY": "this",
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(result.Stdout), "\n") {
		switch {
		case line == "ONLY=this", strings.HasPrefix(line, "PATH="), strings.HasPrefix(line, "PWD="),
			strings.HasPrefix(line, "SHLVL="), strings.HasPrefix(line, "_="):
		default:
			t.Errorf("unexpected inherited variable %q", line)
		}
	}
	env := Environ()
	if env["PATH"] != os.Getenv("PATH") {
		t.Fatal("Environ does not copy the environment")
	}
}

func TestRunInheritsStdin(t *testing.T) {
	capture(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = previous; r.Close() })
	fmt.Fprint(w, "from stdin")
	w.Close()
	result, err := Run([]string{"cat"}, Options{Capture: true})
	if err != nil || result.Stdout != "from stdin" {
		t.Fatalf("stdout %q err %v", result.Stdout, err)
	}
}

func TestRunTimeout(t *testing.T) {
	capture(t)
	start := time.Now()
	_, err := Run([]string{"sleep", "10"}, Options{Timeout: 100 * time.Millisecond, Quiet: true, Capture: true, NoCheck: true})
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout did not kill the child")
	}
	if errs.KindOf(err) != errs.TimeoutExpired || !errs.Is(err, errs.SubprocessError) {
		t.Fatalf("got %v", err)
	}
	if err.Error() != "Command '['sleep', '10']' timed out after 0.1 seconds" {
		t.Fatalf("message %q", err.Error())
	}
}

// openExtraFDs makes sure the descriptor under test is numbered well above 3
// in the parent, so the test proves renumbering instead of passing by luck.
func openExtraFDs(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		f, err := os.Open("/dev/null")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
	}
}

func TestRunPassFDsReadsThroughChildDescriptor(t *testing.T) {
	out, _ := capture(t)
	openExtraFDs(t, 4)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "payload"), []byte("secret data"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, "payload"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dirFD, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dirFD)
	fileFD := int(file.Fd())
	if fileFD <= 4 || dirFD <= 4 {
		t.Fatalf("descriptors too low to prove renumbering: %d %d", fileFD, dirFD)
	}

	// Written exactly as the Python code does: parent numbers, with a
	// suffix on the directory path.
	argv := []string{
		"sh", "-c", `cat "$1"; printf '|'; cat "$2"`, "sh",
		fmt.Sprintf("/proc/self/fd/%d", fileFD),
		fmt.Sprintf("/proc/self/fd/%d/payload", dirFD),
	}
	result, err := Run(argv, Options{Capture: true, PassFDs: []int{fileFD, dirFD}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Stdout != "secret data|secret data" {
		t.Fatalf("child read %q", result.Stdout)
	}
	wantChild := append(append([]string(nil), argv[:4]...), "/proc/self/fd/3", "/proc/self/fd/4/payload")
	if !reflect.DeepEqual(result.ChildArgv, wantChild) {
		t.Fatalf("child argv %q", result.ChildArgv)
	}
	if !strings.Contains(out.String(), fmt.Sprintf("/proc/self/fd/%d/payload", dirFD)) {
		t.Fatalf("echo should show the caller's argv: %q", out.String())
	}
	// The caller still owns the descriptors.
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatalf("caller's file was closed: %v", err)
	}
	if err := syscall.Fstat(dirFD, &syscall.Stat_t{}); err != nil {
		t.Fatalf("caller's dir fd was closed: %v", err)
	}
}

func TestRunPassFDsOnlyPassesListedDescriptors(t *testing.T) {
	capture(t)
	openExtraFDs(t, 2)
	file, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result, err := Run([]string{"sh", "-c", "ls /proc/self/fd"}, Options{Capture: true, PassFDs: []int{int(file.Fd())}})
	if err != nil {
		t.Fatal(err)
	}
	// 0-2, the passed descriptor as 3, and the one ls uses for the listing.
	fds := strings.Fields(result.Stdout)
	if len(fds) > 5 {
		t.Fatalf("child inherited unexpected descriptors: %v", fds)
	}
}

func TestResolveArgv(t *testing.T) {
	got, err := ResolveArgv([]string{"/proc/self/fd/12", "/proc/self/fd/7/", "x/proc/self/fd/0", "--src=/proc/self/fd/7/a"}, []int{7, 12})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/proc/self/fd/4", "/proc/self/fd/3/", "x/proc/self/fd/0", "--src=/proc/self/fd/3/a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	// /proc/self/fd/1 must not match the prefix of /proc/self/fd/12.
	if _, err := ResolveArgv([]string{"/proc/self/fd/12"}, []int{1}); err == nil {
		t.Fatal("unlisted descriptor accepted")
	}
	if _, err := ResolveArgv([]string{"a"}, []int{-1}); !errs.Is(err, errs.ValueError) {
		t.Fatalf("negative fd: %v", err)
	}
}

func TestRunRejectsUnlistedDescriptor(t *testing.T) {
	capture(t)
	_, err := Run([]string{"cat", "/proc/self/fd/9"}, Options{})
	if err == nil || !strings.Contains(err.Error(), "not in PassFDs") {
		t.Fatalf("got %v", err)
	}
}

func TestRunClosedDescriptorIsOSError(t *testing.T) {
	capture(t)
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	fd := int(f.Fd())
	f.Close()
	_, err = Run([]string{"cat", fmt.Sprintf("/proc/self/fd/%d", fd)}, Options{PassFDs: []int{fd}})
	var errno syscall.Errno
	if !errs.Is(err, errs.OSError) || !errors.As(err, &errno) || errno != syscall.EBADF {
		t.Fatalf("got %v", err)
	}
}
