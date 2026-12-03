package tasks

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

// Status of a task.
type Status string

const (
	Starting  Status = "starting"  // created; task-exec has not written state.json yet
	Running   Status = "running"   // task-exec is alive
	Succeeded Status = "succeeded" // exit status 0
	Failed    Status = "failed"    // any other exit status
	Cancelled Status = "cancelled" // ended after a cancel request
	Lost      Status = "lost"      // task-exec is gone without a result (killed, host rebooted)
)

// startGrace is how long a task may stay without state.json before it
// counts as lost (systemd-run or the child failed to start it).
const startGrace = 30 * time.Second

// State is state.json.
type State struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

// Result is result.json.
type Result struct {
	ExitCode   int       `json:"exit_code"`
	FinishedAt time.Time `json:"finished_at"`
}

// Info is a task as the API shows it.
type Info struct {
	Spec
	Argv            []string   `json:"argv"`
	Status          Status     `json:"status"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	ExitCode        *int       `json:"exit_code"`
	CancelRequested bool       `json:"cancel_requested"`
	PID             int        `json:"-"`
}

// Active reports whether the task has not ended.
func (i Info) Active() bool { return i.Status == Starting || i.Status == Running }

// Store is the task directory tree.
type Store struct {
	Root string
	Now  func() time.Time
	// Alive reports whether pid is "web task-exec id"; tests replace it.
	Alive func(pid int, id string) bool
}

// NewStore returns a store at root.
func NewStore(root string) *Store {
	return &Store{Root: root, Now: time.Now, Alive: processIsTaskExec}
}

// processIsTaskExec checks /proc so that a reused PID does not count.
func processIsTaskExec(pid int, id string) bool {
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return err == nil && bytes.Contains(cmdline, []byte("\x00task-exec\x00"+id))
}

// NewID returns a sortable unique ID: UTC time plus random hex.
func NewID(now time.Time) string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return now.UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b)
}

// Dir returns the directory of task id.
func (s *Store) Dir(id string) string { return filepath.Join(s.Root, id) }

// LogPath returns the output log of task id.
func (s *Store) LogPath(id string) string { return filepath.Join(s.Dir(id), "output.log") }

func (s *Store) ensureRoot() error {
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return errs.FromOS(err)
	}
	return errs.FromOS(os.Chmod(s.Root, 0o700))
}

// Create writes a new task directory for spec (whose ID must be set) with
// an empty output log.
func (s *Store) Create(spec Spec) error {
	if !ValidID(spec.ID) {
		return errs.Invalidf("invalid task ID %q", spec.ID)
	}
	if err := spec.Check(); err != nil {
		return err
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	dir := s.Dir(spec.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return errs.FromOS(err)
	}
	if err := writeJSON(filepath.Join(dir, "spec.json"), spec); err != nil {
		return err
	}
	f, err := os.OpenFile(s.LogPath(spec.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errs.FromOS(err)
	}
	return errs.FromOS(f.Close())
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return errs.FromOS(err)
	}
	return security.AtomicWriteFile(path, append(data, '\n'))
}

func readJSON(path string, v any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errs.FromOS(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return false, errs.Invalidf("%s: %v", path, err)
	}
	return true, nil
}

// Spec reads the spec of task id and checks it again.
func (s *Store) Spec(id string) (Spec, error) {
	if !ValidID(id) {
		return Spec{}, errs.Invalidf("invalid task ID %q", id)
	}
	var spec Spec
	found, err := readJSON(filepath.Join(s.Dir(id), "spec.json"), &spec)
	if err != nil {
		return Spec{}, err
	}
	if !found {
		return Spec{}, errs.New(errs.NotFound, "no such task: "+id)
	}
	if spec.ID != id {
		return Spec{}, errs.Invalidf("task %s: spec.json names %s", id, spec.ID)
	}
	return spec, spec.Check()
}

// WriteState and WriteResult are task-exec's records.
func (s *Store) WriteState(id string, st State) error {
	return writeJSON(filepath.Join(s.Dir(id), "state.json"), st)
}

// WriteResult records how the command ended.
func (s *Store) WriteResult(id string, r Result) error {
	return writeJSON(filepath.Join(s.Dir(id), "result.json"), r)
}

// RequestCancel marks task id as cancelled by the user.
func (s *Store) RequestCancel(id string) error {
	return security.AtomicWriteFile(filepath.Join(s.Dir(id), "cancel"), nil)
}

// Load returns task id.
func (s *Store) Load(id string) (Info, error) {
	spec, err := s.Spec(id)
	if err != nil {
		return Info{}, err
	}
	info := Info{Spec: spec, Argv: Argv(spec), Status: Starting}
	dir := s.Dir(id)
	_, err = os.Stat(filepath.Join(dir, "cancel"))
	info.CancelRequested = err == nil
	var st State
	hasState, err := readJSON(filepath.Join(dir, "state.json"), &st)
	if err != nil {
		return Info{}, err
	}
	var res Result
	hasResult, err := readJSON(filepath.Join(dir, "result.json"), &res)
	if err != nil {
		return Info{}, err
	}
	if hasState {
		info.StartedAt, info.PID = &st.StartedAt, st.PID
	}
	switch {
	case hasResult:
		info.FinishedAt, info.ExitCode = &res.FinishedAt, &res.ExitCode
		switch {
		case res.ExitCode == 0:
			info.Status = Succeeded
		case info.CancelRequested:
			info.Status = Cancelled
		default:
			info.Status = Failed
		}
	case hasState && s.Alive(st.PID, id):
		info.Status = Running
	case hasState:
		info.Status = Lost
	case s.Now().Sub(spec.CreatedAt) > startGrace:
		info.Status = Lost
	}
	return info, nil
}

// List returns every task, newest first. Unreadable entries are skipped.
func (s *Store) List() ([]Info, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, errs.FromOS(err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && ValidID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	out := []Info{}
	for _, id := range ids {
		if info, err := s.Load(id); err == nil {
			out = append(out, info)
		}
	}
	return out, nil
}

// LogChunk is part of a task's output.
type LogChunk struct {
	Data   string `json:"data"`
	Offset int64  `json:"offset"` // where the next read starts
	Size   int64  `json:"size"`
}

// ReadLog returns up to max bytes of the output from offset, cut back to
// a UTF-8 boundary (invalid bytes become U+FFFD).
func (s *Store) ReadLog(id string, offset, max int64) (LogChunk, error) {
	if !ValidID(id) {
		return LogChunk{}, errs.Invalidf("invalid task ID %q", id)
	}
	f, err := os.Open(s.LogPath(id))
	if err != nil {
		return LogChunk{}, errs.FromOS(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return LogChunk{}, errs.FromOS(err)
	}
	size := info.Size()
	if offset < 0 || offset > size {
		offset = size
	}
	buf := make([]byte, min(max, size-offset))
	n, err := f.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return LogChunk{}, errs.FromOS(err)
	}
	buf = buf[:n]
	// Do not split a multi-byte character at the end of the chunk (unless
	// that is all there is: a truncated character must not stall reading).
	if cut := incompleteTail(buf); cut > 0 && cut < len(buf) {
		buf = buf[:len(buf)-cut]
	}
	return LogChunk{Data: string(bytes.ToValidUTF8(buf, []byte("�"))), Offset: offset + int64(len(buf)), Size: size}, nil
}

// incompleteTail returns how many trailing bytes start a UTF-8 character
// that the buffer does not complete.
func incompleteTail(b []byte) int {
	for i := 1; i <= 3 && i <= len(b); i++ {
		c := b[len(b)-i]
		if c < 0x80 {
			return 0
		}
		if c >= 0xC0 { // a leading byte
			if !utf8.FullRune(b[len(b)-i:]) {
				return i
			}
			return 0
		}
	}
	return 0
}

// Prune removes ended tasks beyond the newest keep and those older than
// maxAge. Active tasks are never removed.
func (s *Store) Prune(keep int, maxAge time.Duration) error {
	list, err := s.List()
	if err != nil {
		return err
	}
	now := s.Now()
	for i, info := range list {
		if info.Active() {
			continue
		}
		if i >= keep || now.Sub(info.CreatedAt) > maxAge {
			if err := os.RemoveAll(s.Dir(info.ID)); err != nil {
				return errs.FromOS(err)
			}
		}
	}
	return nil
}
