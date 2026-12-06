package lock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

const (
	// RunDueLockRetries is how often run-due retries a busy lock before
	// skipping.
	RunDueLockRetries = 3
	// RetryInterval is the pause between those retries.
	RetryInterval = 100 * time.Millisecond
)

// ErrBusy is returned by Acquire when a non-blocking acquisition (after its
// retries) finds the lock held elsewhere.
var ErrBusy = errors.New("global lock is held by another process")

// sleep pauses between retries; tests replace it. A SIGINT ends it with a
// UserInterrupt.
var sleep = errs.Sleep

// flock is flock(2) that a SIGINT interrupts: Go restarts the system call
// after a signal, so a blocking call runs in a goroutine that is abandoned
// on interrupt (interrupt is the UserInterrupt). EINTR is retried.
func flock(fd, how int) (err, interrupt error) {
	call := func() error {
		for {
			if err := unix.Flock(fd, how); err != unix.EINTR {
				return err
			}
		}
	}
	if how&unix.LOCK_NB != 0 {
		return call(), nil
	}
	result := make(chan error, 1)
	go func() { result <- call() }()
	err, interrupt = errs.Await(result)
	return err, interrupt
}

// held maps the absolute lock path to the process-wide holder, so a nested
// Acquire in the same process is re-entrant. The fd is a plain int that
// stays referenced here, so nothing finalises it early.
var (
	mu   sync.Mutex
	held = map[string]*holding{}
)

type holding struct {
	fd    int
	depth int
}

// Options are GlobalLock's nonblocking and retries arguments. Retries only
// matters with NonBlocking.
type Options struct {
	NonBlocking bool
	Retries     int
}

// Lock is one successful Acquire.
type Lock struct {
	key      string
	released bool
}

// Held reports whether this process holds the global lock on path.
func Held(path string) bool {
	key, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	return held[key] != nil
}

// Acquire takes the global lock. It creates the lock directory as a
// private control directory, opens the file without following a symlink
// (mode 0600), takes flock(LOCK_EX), and writes the holder line. A nested
// call for the same path in this process succeeds at once.
func Acquire(path string, opts Options) (*Lock, error) {
	key, err := filepath.Abs(path)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	mu.Lock()
	if h := held[key]; h != nil {
		h.depth++
		mu.Unlock()
		return &Lock{key: key}, nil
	}
	mu.Unlock()

	dir, name := filepath.Dir(path), filepath.Base(path)
	if _, err := security.EnsureControlDirectory(dir); err != nil {
		return nil, err
	}
	fd, err := openLockFile(dir, name)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	how := unix.LOCK_EX
	if opts.NonBlocking {
		how |= unix.LOCK_NB
	}
	for attempt := 0; ; {
		err, interrupt := flock(fd, how)
		if interrupt != nil {
			// The handle stays open: the goroutine blocked in flock still
			// uses fd.
			return nil, interrupt
		}
		if err == nil {
			break
		}
		if err != unix.EWOULDBLOCK || attempt >= opts.Retries {
			_ = unix.Close(fd)
			if err == unix.EWOULDBLOCK {
				return nil, ErrBusy
			}
			return nil, errs.FromOS(err)
		}
		attempt++
		if err := sleep(RetryInterval); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
	}
	line := fmt.Sprintf("pid=%d started=%s\n", unix.Getpid(), time.Now().Format("2006-01-02T15:04:05.000000-07:00"))
	if err := writeHolder(fd, line); err != nil {
		_ = unix.Close(fd) // closing drops the flock
		return nil, errs.FromOS(err)
	}
	mu.Lock()
	held[key] = &holding{fd: fd, depth: 1}
	mu.Unlock()
	return &Lock{key: key}, nil
}

func openLockFile(dir, name string) (int, error) {
	parent, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(parent)
	fd, err := unix.Openat(parent, name, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, err
	}
	if err := unix.Fchmod(fd, 0o600); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// writeHolder replaces the file content with line ("" clears it).
func writeHolder(fd int, line string) error {
	if err := unix.Ftruncate(fd, 0); err != nil {
		return err
	}
	if line == "" {
		return nil
	}
	_, err := unix.Pwrite(fd, []byte(line), 0)
	return err
}

// Release drops the lock. The outermost release clears the
// holder line, then unlocks and closes. Releasing twice is harmless.
func (l *Lock) Release() {
	if l == nil || l.released {
		return
	}
	l.released = true
	mu.Lock()
	h := held[l.key]
	if h == nil {
		mu.Unlock()
		return
	}
	if h.depth--; h.depth > 0 {
		mu.Unlock()
		return
	}
	delete(held, l.key)
	mu.Unlock()
	// Clear the holder line first so a stale pid/started never survives.
	_ = writeHolder(h.fd, "")
	_ = unix.Flock(h.fd, unix.LOCK_UN)
	_ = unix.Close(h.fd)
}

// HolderInfo is what Holder returns. PID is 0 and Started is "" when the
// line has no such field.
type HolderInfo struct {
	PID     int
	Started string
}

// Holder returns nil when the file is missing
// or no other open file description holds the lock, without blocking,
// creating or modifying anything. A symlink or other open error is returned.
func Holder(path string) (*HolderInfo, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ENOENT {
			return nil, nil
		}
		return nil, errs.FromOS(err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, errs.FromOS(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil
	}
	switch err := unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB); err {
	case nil:
		_ = unix.Flock(fd, unix.LOCK_UN)
		return nil, nil
	case unix.EWOULDBLOCK:
	default:
		return nil, errs.FromOS(err)
	}
	buf := make([]byte, 4096)
	n, err := unix.Read(fd, buf)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	info := &HolderInfo{}
	for _, item := range strings.Fields(strings.ToValidUTF8(string(buf[:n]), "�")) {
		key, value, ok := strings.Cut(item, "=")
		switch {
		case !ok:
		case key == "pid":
			if pid, err := strconv.Atoi(value); err == nil && pid >= 0 && value[0] != '+' {
				info.PID = pid
			}
		case key == "started":
			info.Started = value
		}
	}
	if info.PID == 0 {
		info.PID = procLockHolderPID(uint64(st.Dev), st.Ino)
	}
	return info, nil
}

// procLocksPath is Linux's procfs lock table; tests replace it.
var procLocksPath = "/proc/locks"

// procLockHolderPID inspects /proc/locks for an active FLOCK WRITE holder on
// (dev, ino), returning its PID or 0 when unavailable or hidden across PID namespaces.
func procLockHolderPID(dev, ino uint64) int {
	if procLocksPath == "" {
		return 0
	}
	data, err := os.ReadFile(procLocksPath)
	if err != nil {
		return 0
	}
	wantMaj, wantMin := unix.Major(dev), unix.Minor(dev)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[1] != "FLOCK" || fields[3] != "WRITE" {
			continue
		}
		parts := strings.Split(fields[5], ":")
		if len(parts) != 3 {
			continue
		}
		maj, err1 := strconv.ParseUint(parts[0], 16, 32)
		min, err2 := strconv.ParseUint(parts[1], 16, 32)
		gotIno, err3 := strconv.ParseUint(parts[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if uint32(maj) != wantMaj || uint32(min) != wantMin || gotIno != ino {
			continue
		}
		if pid, err := strconv.Atoi(fields[4]); err == nil && pid > 0 {
			return pid
		}
	}
	return 0
}
