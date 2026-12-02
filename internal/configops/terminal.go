package configops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Seams for the terminal the config commands talk to; tests replace them.
var (
	// stdin is where prompts and the pasted keys come from. The pasted
	// private key is read by age itself from this descriptor, so prompts
	// read it one byte at a time and never buffer past their line.
	stdin = os.Stdin
	// isTerminal is [[ -t 0 ]] for stdin.
	isTerminal = func(f *os.File) bool {
		_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
		return err == nil
	}
)

type lineRead struct {
	line string
	err  error
}

// prompt is bash's `read -r -p PROMPT`: the prompt goes to stderr when
// stdin is a terminal, then one line is read without its newline. The
// read can be interrupted (SIGINT, SIGTERM, SIGHUP). At end of input
// without a line it fails with status 1, as read does under set -e.
func prompt(text string) (string, error) {
	if isTerminal(stdin) {
		fmt.Fprint(stdio.Err, text)
	}
	ch := make(chan lineRead, 1)
	go func() {
		var line []byte
		buf := make([]byte, 1)
		for {
			n, err := stdin.Read(buf)
			if n == 1 {
				if buf[0] == '\n' {
					ch <- lineRead{string(line), nil}
					return
				}
				line = append(line, buf[0])
				continue
			}
			if err != nil {
				ch <- lineRead{string(line), err}
				return
			}
		}
	}()
	read, err := errs.Await(ch)
	if err != nil {
		return "", err
	}
	if read.err != nil {
		if read.err == io.EOF {
			return "", errs.Exit(1)
		}
		return "", errs.FromOS(read.err)
	}
	return read.line, nil
}

// echoOff disables terminal echo on stdin while a private key is pasted
// and returns the function that restores it and ends the line, as the
// scripts' stty -echo and restore_terminal did. Without a terminal it
// does nothing.
func echoOff() func() {
	if !isTerminal(stdin) {
		return func() {}
	}
	fd := int(stdin.Fd())
	saved, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return func() {}
	}
	quiet := *saved
	quiet.Lflag &^= unix.ECHO
	_ = unix.IoctlSetTermios(fd, unix.TCSETS, &quiet)
	restored := false
	return func() {
		if !restored {
			restored = true
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, saved)
			fmt.Fprintln(stdio.Err)
		}
	}
}

// tool runs an external tool (age, runuser) with explicit stdio and
// returns its exit status the way bash reports it (128+N for a signal).
// The wait can be interrupted: the child is killed and the
// KeyboardInterrupt returned.
func tool(argv []string, in io.Reader, out, errOut io.Writer) (int, error) {
	if err := errs.TakeInterrupt(); err != nil {
		return 0, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	if err := cmd.Start(); err != nil {
		return 0, errs.FromOS(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waitErr, interrupt := errs.Await(done)
	if interrupt != nil {
		_ = cmd.Process.Kill()
		<-done
		return 0, interrupt
	}
	return exitStatus(cmd, waitErr)
}

func exitStatus(cmd *exec.Cmd, waitErr error) (int, error) {
	var exit *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exit) {
		return 0, errs.FromOS(waitErr)
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return cmd.ProcessState.ExitCode(), nil
}
