package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Options configure Run. The zero value checks the exit status, captures
// and replays output, and uses the inherited cwd and environment.
type Options struct {
	// Dir is the working directory; "" runs in the current directory.
	Dir string
	// Env nil inherits os.Environ(); a non-nil map (even an empty one) is
	// the complete environment. Use Environ() for a copy of the current one.
	Env map[string]string
	// NoCheck means a non-zero exit is not an error.
	NoCheck bool
	// Capture returns the output in Result instead of replaying it.
	Capture bool
	// PassFDs lists descriptors the child inherits. See the package comment.
	PassFDs []int
	// Quiet suppresses the "+ cmd" line.
	Quiet bool
	// Stdin nil inherits os.Stdin; otherwise the child reads from it.
	Stdin io.Reader
	// Timeout of 0 means none. When it expires the child is killed and a
	// TimedOut error is returned.
	Timeout time.Duration
}

// Result describes a finished command.
type Result struct {
	// Argv is the command as the caller wrote it.
	Argv []string
	// ChildArgv is the command as the child received it (fd paths
	// renumbered).
	ChildArgv []string
	// ReturnCode is the exit status, or -N when killed by signal N.
	ReturnCode int
	// Stdout and Stderr are set only when the output was captured
	// (Capture, or the default check mode).
	Stdout string
	Stderr string
}

// Func is the signature of Run, used for the per-package run variable and
// for explicit runner parameters.
type Func func(argv []string, opts Options) (Result, error)

// Run runs argv. See the package comment for the exact behaviour.
func Run(argv []string, opts Options) (Result, error) {
	if len(argv) == 0 {
		panic("runner.Run: empty argv")
	}
	// A SIGINT that arrived since the last blocking point is delivered as a
	// UserInterrupt before anything is started.
	if err := errs.TakeInterrupt(); err != nil {
		return Result{Argv: append([]string(nil), argv...)}, err
	}
	if !opts.Quiet {
		fmt.Fprintln(stdio.Out, "+", shlex.Join(argv))
	}
	result := Result{Argv: append([]string(nil), argv...)}
	childArgv, err := ResolveArgv(argv, opts.PassFDs)
	if err != nil {
		return result, err
	}
	result.ChildArgv = childArgv

	mustCapture := opts.Capture || !opts.NoCheck
	cmd, extra, err := command(childArgv, opts)
	if err != nil {
		return result, err
	}
	defer func() { closeAll(extra) }()

	var stdout, stderr bytes.Buffer
	cmd.Stdin = os.Stdin
	if opts.Stdin != nil {
		cmd.Stdin = opts.Stdin
	}
	if mustCapture {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
	} else {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	}

	ctx := context.Background()
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	if err := cmd.Start(); err != nil {
		return result, startError(err, argv[0], opts.Dir)
	}
	closeAll(extra)
	extra = nil
	waitErr, killed, interrupted := wait(ctx, cmd)
	if interrupted {
		return result, errs.TakeInterrupt()
	}
	if cmd.ProcessState != nil && !cmd.ProcessState.Success() {
		awaitInterruptRace()
	}
	// A SIGINT during the run is a UserInterrupt whatever the child's
	// status.
	if err := errs.TakeInterrupt(); err != nil {
		return result, err
	}
	if mustCapture {
		result.Stdout = universalNewlines(stdout.String())
		result.Stderr = universalNewlines(stderr.String())
	}
	if killed {
		return result, timeoutError(argv, opts.Timeout)
	}
	if cmd.ProcessState == nil {
		return result, waitErr
	}
	result.ReturnCode = returnCode(cmd.ProcessState)

	if !opts.NoCheck && result.ReturnCode != 0 {
		return result, &CommandError{
			Cmd:        append([]string(nil), argv...),
			ReturnCode: result.ReturnCode,
			Cwd:        opts.Dir,
			Stdout:     result.Stdout,
			Stderr:     result.Stderr,
		}
	}
	if mustCapture && !opts.Capture {
		if result.Stdout != "" {
			fmt.Fprint(stdio.Out, result.Stdout)
		}
		if result.Stderr != "" {
			fmt.Fprint(stdio.Err, result.Stderr)
		}
	}
	return result, nil
}

// Interrupt timing, replaced by tests.
var (
	// sigintWait is how long an interrupted run waits for the child, which normally got the terminal's SIGINT too,
	// before killing it.
	sigintWait = 250 * time.Millisecond
	// interruptRace is how long a failed child's status waits for the
	// SIGINT that may have killed it to be recorded. The terminal signals
	// the child and backupctl at once, but the signal reaches Go code
	// through a goroutine, which can lose the race against the child's
	// exit.
	interruptRace = 50 * time.Millisecond
)

// wait waits for cmd, killing it with SIGKILL when ctx expires and then
// collecting its output. On a SIGINT it waits sigintWait for the child,
// SIGKILLs it if it is still running, and returns without reaping it or
// reading the rest of its output (interrupted is true; the interrupt stays
// pending for the caller to take).
func wait(ctx context.Context, cmd *exec.Cmd) (err error, killed, interrupted bool) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return err, false, false
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return <-done, true, false
		case <-errs.Interrupted():
			if !errs.InterruptPending() {
				continue
			}
			select {
			case <-done:
			case <-time.After(sigintWait):
				_ = cmd.Process.Kill()
			}
			return nil, false, true
		}
	}
}

// awaitInterruptRace gives a SIGINT that is being recorded up to
// interruptRace to arrive.
func awaitInterruptRace() {
	select {
	case <-errs.Interrupted():
	case <-time.After(interruptRace):
	}
}

// Environ returns a copy of the current environment as a map.
func Environ() map[string]string {
	env := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

func command(childArgv []string, opts Options) (*exec.Cmd, []*os.File, error) {
	path, err := lookPath(childArgv[0], opts.Env)
	if err != nil {
		return nil, nil, err
	}
	cmd := &exec.Cmd{Path: path, Args: childArgv, Dir: opts.Dir}
	if opts.Env != nil {
		cmd.Env = envList(opts.Env)
	}
	extra, err := dupFDs(opts.PassFDs)
	if err != nil {
		return nil, nil, err
	}
	cmd.ExtraFiles = extra
	return cmd, extra, nil
}

func envList(env map[string]string) []string {
	list := make([]string, 0, len(env))
	for k, v := range env {
		list = append(list, k+"="+v)
	}
	sort.Strings(list)
	return list
}

// lookPath resolves argv[0]: names containing a slash are used as given;
// others are searched on PATH from env (or from the process environment
// when env is nil), defaulting to /bin:/usr/bin. A non-executable match
// only matters when nothing better is found, and then yields a
// Permission instead of NotFound.
func lookPath(name string, env map[string]string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	var pathList string
	var ok bool
	if env != nil {
		pathList, ok = env["PATH"]
	} else {
		pathList, ok = os.LookupEnv("PATH")
	}
	if !ok || pathList == "" {
		pathList = "/bin:/usr/bin"
	}
	errno := syscall.ENOENT
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" {
			dir = "."
		}
		candidate := dir + "/" + name
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if syscall.Access(candidate, 1) == nil {
			return candidate, nil
		}
		errno = syscall.EACCES
	}
	return "", errs.FromErrno(errno, name)
}

// startError maps an exec start failure to an OS-kind error.
func startError(err error, argv0, dir string) error {
	errno := syscall.Errno(0)
	if !errors.As(err, &errno) {
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
			errno = syscall.ENOENT
		case errors.Is(err, fs.ErrPermission):
			errno = syscall.EACCES
		default:
			return errs.Errorf(errs.OS, "%w", err)
		}
	}
	filename := argv0
	if dir != "" {
		// The error should name cwd when the child's chdir failed. Go
		// reports both cases the same way, so check the directory.
		if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() || syscall.Access(dir, 1) != nil {
			filename = dir
		}
	}
	return errs.FromErrno(errno, filename)
}

func timeoutError(argv []string, timeout time.Duration) error {
	seconds := strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)
	return errs.New(errs.TimedOut, fmt.Sprintf(
		"command timed out after %s seconds: %s", seconds, shlex.Join(argv)))
}

func returnCode(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return state.ExitCode()
}

func universalNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

var procFD = regexp.MustCompile(`/proc/self/fd/([0-9]+)`)

// ResolveArgv returns argv as the child sees it when passFDs are passed:
// every "/proc/self/fd/<n>" whose next character is not a digit is
// renumbered to 3+i, where i is n's index in passFDs. Descriptors 0-2 are
// left alone; any other descriptor not in passFDs is an error. Fakes use
// this to record what the child would receive.
func ResolveArgv(argv []string, passFDs []int) ([]string, error) {
	child := make(map[int]int, len(passFDs))
	for i, fd := range passFDs {
		if fd < 0 {
			return nil, errs.Invalidf("bad value(s) in fds_to_keep")
		}
		if _, dup := child[fd]; !dup {
			child[fd] = 3 + i
		}
	}
	out := make([]string, len(argv))
	for i, arg := range argv {
		var failure error
		out[i] = procFD.ReplaceAllStringFunc(arg, func(match string) string {
			n, err := strconv.Atoi(strings.TrimPrefix(match, "/proc/self/fd/"))
			if err != nil || n <= 2 {
				return match
			}
			mapped, ok := child[n]
			if !ok {
				failure = errs.Invalidf("argument %q names /proc/self/fd/%d, which is not in PassFDs", arg, n)
				return match
			}
			return "/proc/self/fd/" + strconv.Itoa(mapped)
		})
		if failure != nil {
			return nil, failure
		}
	}
	return out, nil
}

// dupFDs duplicates each descriptor (close-on-exec in the parent) so the
// child can receive it via ExtraFiles while the caller keeps ownership of
// the original.
func dupFDs(fds []int) ([]*os.File, error) {
	files := make([]*os.File, 0, len(fds))
	for _, fd := range fds {
		dup, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_DUPFD_CLOEXEC, 0)
		if e != 0 {
			closeAll(files)
			return nil, errs.FromErrno(e)
		}
		files = append(files, os.NewFile(dup, "fd"+strconv.Itoa(fd)))
	}
	return files, nil
}

func closeAll(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}
