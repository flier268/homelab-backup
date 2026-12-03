package web

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// auditMaxSize rotates audit.log to audit.log.1 (one generation).
const auditMaxSize = 1 << 20

// AuditEntry is one line of audit.log. Request bodies are never logged.
type AuditEntry struct {
	Time   time.Time `json:"time"`
	Client string    `json:"client"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

// Audit records sign-ins, tasks and timer changes in audit.log (0600)
// and in the server log (the journal).
type Audit struct {
	Path string
	Log  *log.Logger
	Now  func() time.Time
	mu   sync.Mutex
}

// Record appends an entry; a failure to write is logged, not returned.
func (a *Audit) Record(client, action, detail string) {
	e := AuditEntry{Time: a.Now().UTC(), Client: client, Action: action, Detail: detail}
	a.Log.Printf("audit: %s %s %s", client, action, detail)
	if err := a.append(e); err != nil {
		a.Log.Printf("cannot write %s: %v", a.Path, err)
	}
}

func (a *Audit) append(e AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(a.Path), 0o700); err != nil {
		return err
	}
	if info, err := os.Stat(a.Path); err == nil && info.Size() > auditMaxSize {
		if err := os.Rename(a.Path, a.Path+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(a.Path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(e)
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Recent returns up to n entries, newest first.
func (a *Audit) Recent(n int) ([]AuditEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var all []AuditEntry
	for _, path := range []string{a.Path + ".1", a.Path} {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e AuditEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				all = append(all, e)
			}
		}
		f.Close()
	}
	out := make([]AuditEntry, 0, min(n, len(all)))
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, all[i])
	}
	return out, nil
}
