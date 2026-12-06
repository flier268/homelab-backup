package lock

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func lockPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "backupctl.lock")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// hold takes the flock through a separate open file description and writes
// content, like another process would.
func hold(t *testing.T, path, content string) int {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := writeHolder(fd, content); err != nil {
		t.Fatal(err)
	}
	return fd
}

func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	prev := sleep
	sleep = func(d time.Duration) error { slept = append(slept, d); return nil }
	t.Cleanup(func() { sleep = prev })
	return &slept
}

func TestGlobalLockIsReentrantForCommandLevelLocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locks", "backupctl.lock")
	outer, err := Acquire(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	inner, err := Acquire(path, Options{NonBlocking: true})
	if err != nil {
		t.Fatal(err)
	}
	inner.Release()
	outer.Release()
	again, err := Acquire(path, Options{NonBlocking: true})
	if err != nil {
		t.Fatal(err)
	}
	again.Release()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file: %v %v", info, err)
	}
}

// A lock file in a missing custom directory creates that directory as a
// private one.
func TestGlobalLockCreatesCustomPrivateParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom", "locks", "backupctl.lock")
	l, err := Acquire(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("lock file: %v %v", info, err)
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("lock parent mode %o, want 700", mode)
	}
}

func TestReleaseClearsHolderLine(t *testing.T) {
	path := lockPath(t)
	l, err := Acquire(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); !strings.HasPrefix(got, "pid="+strconv.Itoa(os.Getpid())+" started=") || !strings.HasSuffix(got, "\n") {
		t.Fatalf("holder line: %q", got)
	}
	l.Release()
	l.Release() // harmless
	if got := readFile(t, path); got != "" {
		t.Fatalf("not cleared: %q", got)
	}
	if Held(path) {
		t.Fatal("still held")
	}
}

func TestNestedReleaseKeepsLineUntilOutermostExit(t *testing.T) {
	path := lockPath(t)
	outer, _ := Acquire(path, Options{})
	inner, err := Acquire(path, Options{NonBlocking: true})
	if err != nil {
		t.Fatal(err)
	}
	inner.Release()
	if !strings.Contains(readFile(t, path), "pid=") || !Held(path) {
		t.Fatal("released too early")
	}
	outer.Release()
	if readFile(t, path) != "" || Held(path) {
		t.Fatal("not released")
	}
}

func TestReleaseAfterErrorStillClearsAndUnlocks(t *testing.T) {
	path := lockPath(t)
	func() {
		l, err := Acquire(path, Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
	}()
	if readFile(t, path) != "" {
		t.Fatal("not cleared")
	}
	if info, err := Holder(path); info != nil || err != nil {
		t.Fatalf("holder %v %v", info, err)
	}
}

func TestBusyLockIsRetriedThreeTimes(t *testing.T) {
	path := lockPath(t)
	slept := noSleep(t)
	hold(t, path, "pid=1 started=x\n")
	_, err := Acquire(path, Options{NonBlocking: true, Retries: RunDueLockRetries})
	if !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if len(*slept) != 3 || (*slept)[0] != 100*time.Millisecond || RunDueLockRetries != 3 {
		t.Fatalf("slept %v", *slept)
	}
	if got := readFile(t, path); got != "pid=1 started=x\n" {
		t.Fatalf("holder line touched: %q", got)
	}
}

func TestLockReleasedDuringRetryIsAcquired(t *testing.T) {
	path := lockPath(t)
	fd := hold(t, path, "pid=1 started=x\n")
	calls := 0
	prev := sleep
	sleep = func(time.Duration) error { calls++; unix.Flock(fd, unix.LOCK_UN); return nil }
	t.Cleanup(func() { sleep = prev })
	l, err := Acquire(path, Options{NonBlocking: true, Retries: 3})
	if err != nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	l.Release()
}

func TestDefaultHasNoRetries(t *testing.T) {
	path := lockPath(t)
	slept := noSleep(t)
	hold(t, path, "pid=1 started=x\n")
	if _, err := Acquire(path, Options{NonBlocking: true}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if len(*slept) != 0 {
		t.Fatal("slept")
	}
}

func TestSymlinkLockFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.WriteFile(target, nil, 0o600)
	path := filepath.Join(dir, "lock")
	os.Symlink(target, path)
	if _, err := Acquire(path, Options{}); err == nil {
		t.Fatal("followed symlink")
	}
	if _, err := Holder(path); err == nil {
		t.Fatal("Holder followed symlink")
	}
}

func TestUnsafeLockDirectoryIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "open")
	os.Mkdir(dir, 0o700)
	os.Chmod(dir, 0o777)
	if _, err := Acquire(filepath.Join(dir, "lock"), Options{}); err == nil {
		t.Fatal("accepted group/world writable directory")
	}
}

func TestHolderMissingFileIsNotHeldAndNotCreated(t *testing.T) {
	path := lockPath(t)
	if info, err := Holder(path); info != nil || err != nil {
		t.Fatalf("%v %v", info, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created")
	}
}

func TestHolderUnheldFileIsNotHeld(t *testing.T) {
	path := lockPath(t)
	os.WriteFile(path, []byte("pid=1 started=2026-10-11T00:00:00+08:00\n"), 0o600)
	if info, err := Holder(path); info != nil || err != nil {
		t.Fatalf("%v %v", info, err)
	}
}

func TestHolderHeldFileReportsPIDAndStarted(t *testing.T) {
	path := lockPath(t)
	hold(t, path, "pid=4242 started=2026-10-11T00:00:00+08:00\n")
	info, err := Holder(path)
	if err != nil || info == nil || *info != (HolderInfo{PID: 4242, Started: "2026-10-11T00:00:00+08:00"}) {
		t.Fatalf("%v %v", info, err)
	}
	// Garbage fields leave the zero values when /proc/locks is unavailable.
	prevProcLocks := procLocksPath
	procLocksPath = ""
	t.Cleanup(func() { procLocksPath = prevProcLocks })
	other := lockPath(t)
	hold(t, other, "pid=abc started=garbage extra\n")
	if info, _ := Holder(other); info == nil || info.PID != 0 || info.Started != "garbage" {
		t.Fatalf("%v", info)
	}
}

func TestHolderFallsBackToProcLocks(t *testing.T) {
	if _, err := os.ReadFile("/proc/locks"); err == nil {
		path := lockPath(t)
		hold(t, path, "")
		info, err := Holder(path)
		if err != nil || info == nil || info.PID != os.Getpid() || info.Started != "" {
			t.Fatalf("real /proc/locks fallback: %+v %v", info, err)
		}
	}

	path := lockPath(t)
	hold(t, path, "")
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	devID := fmt.Sprintf("%02x:%02x:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), st.Ino)
	locksFile := filepath.Join(t.TempDir(), "locks")
	content := strings.Join([]string{
		fmt.Sprintf("1: -> FLOCK  ADVISORY  WRITE 1111 %s 0 EOF", devID),
		fmt.Sprintf("2: FLOCK  ADVISORY  READ  2222 %s 0 EOF", devID),
		fmt.Sprintf("3: POSIX  ADVISORY  WRITE 3333 %s 0 EOF", devID),
		fmt.Sprintf("4: FLOCK  ADVISORY  WRITE -1 %s 0 EOF", devID),
		"5: FLOCK  ADVISORY  WRITE 4444 ff:ff:999999 0 EOF",
		fmt.Sprintf("6: FLOCK  ADVISORY  WRITE 9876 %s 0 EOF", devID),
	}, "\n") + "\n"
	if err := os.WriteFile(locksFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := procLocksPath
	procLocksPath = locksFile
	t.Cleanup(func() { procLocksPath = prev })

	info, err := Holder(path)
	if err != nil || info == nil || info.PID != 9876 || info.Started != "" {
		t.Fatalf("synthetic /proc/locks fallback: %+v %v", info, err)
	}
}

func TestHolderInspectionDoesNotModifyFileOrReleaseLock(t *testing.T) {
	path := lockPath(t)
	content := "pid=4242 started=2026-10-11T00:00:00+08:00\n"
	hold(t, path, content)
	Holder(path)
	if readFile(t, path) != content {
		t.Fatal("modified")
	}
	fd, _ := unix.Open(path, unix.O_RDONLY, 0)
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != unix.EWOULDBLOCK {
		t.Fatalf("lock released: %v", err)
	}
}

func TestGlobalLockIsSeenAsHeld(t *testing.T) {
	path := lockPath(t)
	l, err := Acquire(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := Holder(path)
	if err != nil || info == nil || info.PID != os.Getpid() {
		t.Fatalf("%v %v", info, err)
	}
	if _, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", info.Started); err != nil {
		t.Fatalf("started %q: %v", info.Started, err)
	}
	l.Release()
	if info, _ := Holder(path); info != nil {
		t.Fatal("still held after release")
	}
}

// The child process holds the lock; the parent sees it as another process.
func TestLockAcrossProcesses(t *testing.T) {
	if path := os.Getenv("LOCK_TEST_CHILD"); path != "" {
		l, err := Acquire(path, Options{})
		if err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString("ready\n")
		bufio.NewReader(os.Stdin).ReadString('\n')
		l.Release()
		os.Exit(0)
	}
	path := lockPath(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockAcrossProcesses$")
	cmd.Env = append(os.Environ(), "LOCK_TEST_CHILD="+path)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(stdout).ReadString('\n'); line != "ready\n" {
		t.Fatalf("child: %q", line)
	}
	info, err := Holder(path)
	if err != nil || info == nil || info.PID != cmd.Process.Pid {
		t.Fatalf("holder %v %v, child %d", info, err, cmd.Process.Pid)
	}
	if _, err := Acquire(path, Options{NonBlocking: true}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	stdin.Write([]byte("\n"))
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "" {
		t.Fatalf("child left %q", got)
	}
	l, err := Acquire(path, Options{NonBlocking: true})
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
}
