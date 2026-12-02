package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

const helperEnv = "BACKUPCTL_INTERRUPT_HELPER_DIR"

// TestInterruptHelper is the backupctl process of TestInterruptUnwinds: a
// stop-mode backup in miniature, through the real signal handler, lock loop,
// runner and exit mapping. It stops the "app" service with the fake docker,
// restarts it in a deferred cleanup (as capture.captureStop does) and runs a
// long "restic backup" that the test interrupts.
func TestInterruptHelper(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("helper process for TestInterruptUnwinds")
	}
	lockPath := filepath.Join(dir, "lock", "backupctl.lock")
	geteuid = func() int { return 0 }
	lockFile = func() (string, error) { return lockPath, nil }
	cfg = func() (types.GlobalConfig, error) { return types.GlobalConfig{"lock_file": lockPath}, nil }
	commands["backup"] = func(types.GlobalConfig, *args) (err error) {
		compose := []string{"docker", "compose", "--project-directory", dir}
		if _, err := runner.Run(append(compose, "stop", "app"), runner.Options{}); err != nil {
			return err
		}
		defer runner.RunCleanup(&err, "service restart", func() error {
			_, err := runner.Run(append(compose, "start", "app"), runner.Options{})
			return err
		})
		_, err = runner.Run([]string{"restic", "backup", dir}, runner.Options{})
		return err
	}
	HandleInterrupt()
	os.Exit(Main([]string{"backup", "app"}))
}

// Ctrl-C while restic runs: the stopped service is started again, the global
// lock is released (holder line cleared) and the exit status is 130. Both
// the terminal case (SIGINT to the whole foreground process group) and
// "kill -INT <backupctl pid>" (the child is then killed by backupctl).
func TestInterruptUnwinds(t *testing.T) {
	for _, toGroup := range []bool{true, false} {
		name := "pid"
		if toGroup {
			name = "group"
		}
		t.Run(name, func(t *testing.T) { runInterrupted(t, toGroup) })
	}
}

func runInterrupted(t *testing.T, toGroup bool) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "docker.log")
	resticPID := filepath.Join(dir, "restic.pid")
	writeScript(t, filepath.Join(bin, "docker"), `echo "$*" >> `+log)
	writeScript(t, filepath.Join(bin, "restic"), `echo $$ > `+resticPID+`.tmp; mv `+resticPID+`.tmp `+resticPID+`; exec sleep 60`)

	cmd := exec.Command(os.Args[0], "-test.run=^TestInterruptHelper$")
	cmd.Env = append(os.Environ(), helperEnv+"="+dir, "PATH="+bin+":"+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })

	var child int
	for deadline := time.Now().Add(20 * time.Second); ; {
		if data, err := os.ReadFile(resticPID); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restic never started; stdout %q stderr %q", stdout.String(), stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	target := cmd.Process.Pid
	if toGroup {
		target = -target
	}
	if err := syscall.Kill(target, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("backupctl did not exit after SIGINT")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("exit %v; stdout %q stderr %q", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "ERROR: interrupted by user\n") {
		t.Fatalf("stderr %q", stderr.String())
	}
	logged, _ := os.ReadFile(log)
	prefix := "compose --project-directory " + dir + " "
	if string(logged) != prefix+"stop app\n"+prefix+"start app\n" {
		t.Fatalf("docker calls %q", logged)
	}
	holder, err := os.ReadFile(filepath.Join(dir, "lock", "backupctl.lock"))
	if err != nil || len(holder) != 0 {
		t.Fatalf("lock holder line %q (%v)", holder, err)
	}
	if syscall.Kill(child, 0) == nil {
		if stat, _ := os.ReadFile("/proc/" + strconv.Itoa(child) + "/stat"); !strings.Contains(string(stat), ") Z ") {
			t.Fatalf("restic %d still running", child)
		}
	}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}
