package web

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/web/auth"
	"github.com/flier268/homelab-backup/internal/web/tasks"
)

const (
	// maxActiveTasks bounds tasks running at once (read-only ones included).
	maxActiveTasks = 4
	keepTasks      = 200
	maxTaskAge     = 30 * 24 * time.Hour
	maxLogChunk    = 256 << 10
)

type taskRequest struct {
	Kind     tasks.Kind `json:"kind"`
	Services []string   `json:"services"`
	Snapshot string     `json:"snapshot"`
	DryRun   bool       `json:"dry_run"`
	// restore-apply: the downloaded restore and whether to start the stack.
	RestoreID string `json:"restore_id"`
	Start     bool   `json:"start"`
	// restore-install-manifest: the reviewed manifest's digest (and
	// restore_id).
	SHA256 string `json:"sha256"`
	// snapshot-delete: reclaim space at once.
	Prune bool `json:"prune"`
	// restore-clean: SERVICE/RESTORE_ID targets, or ["all"].
	Targets []string `json:"targets"`
	// Destructive kinds: the administrator password and the confirmation
	// word (confirmWord).
	AdminPassword string `json:"admin_password"`
	Confirm       string `json:"confirm"`
}

// confirmWord is what the user types to confirm a destructive task: the
// service's name, or "delete" for removing downloaded restores.
func confirmWord(s tasks.Spec) string {
	if s.Kind == tasks.RestoreClean {
		return "delete"
	}
	return s.Services[0]
}

// tasksOverview is GET /api/tasks.
type tasksOverview struct {
	Backend         string       `json:"backend"`
	SurvivesRestart bool         `json:"survives_restart"`
	Unavailable     *string      `json:"unavailable"`
	Kinds           []tasks.Kind `json:"kinds"`
	Tasks           []tasks.Info `json:"tasks"`
}

func (s *Server) handleTaskList(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	list, err := s.tasks.List()
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	if len(list) > keepTasks {
		list = list[:keepTasks]
	}
	o := tasksOverview{Kinds: tasks.Kinds, Tasks: list}
	if s.executor == nil {
		o.Unavailable = ptr(s.executorProblem)
	} else {
		o.Backend, o.SurvivesRestart = s.executor.Name(), s.executor.SurvivesRestart()
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) handleTaskCreate(w http.ResponseWriter, r *http.Request, _ string, session auth.Session) {
	var req taskRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"kind\": ..., \"services\": [...], \"snapshot\": ..., \"dry_run\": ...}")
		return
	}
	if s.executor == nil {
		writeError(w, http.StatusServiceUnavailable, s.executorProblem)
		return
	}
	client := clientAddress(r)
	now := s.now()
	spec := tasks.Spec{ID: tasks.NewID(now), Kind: req.Kind, Services: req.Services, Snapshot: req.Snapshot,
		DryRun: req.DryRun, Start: req.Start, Prune: req.Prune, Targets: req.Targets, SHA256: req.SHA256, CreatedAt: now, Client: client}
	if (req.Kind == tasks.RestoreApply || req.Kind == tasks.RestoreInstallManifest) && len(req.Services) == 1 {
		c, err := s.loadConfig()
		if err != nil {
			writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
			return
		}
		if !tasks.RestoreIDRE.MatchString(req.RestoreID) {
			writeError(w, http.StatusBadRequest, "restore_id must be a downloaded restore's ID (YYYYMMDD-HHMMSS-NNNNNNNNN)")
			return
		}
		spec.RestoreDir = filepath.Join(str(c["restore_root"]), req.Services[0], req.RestoreID)
	}
	if err := spec.Check(); err != nil {
		writeErrorFrom(w, http.StatusBadRequest, "", err)
		return
	}
	if tasks.Destructive(spec.Kind) {
		if strings.TrimSpace(req.Confirm) != confirmWord(spec) {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("type %q to confirm", confirmWord(spec)))
			return
		}
		if !s.accountAuth(w, r, session, req.AdminPassword, "task.confirm") {
			return
		}
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	list, err := s.tasks.List()
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	active := 0
	for _, t := range list {
		if !t.Active() {
			continue
		}
		active++
		if !tasks.ReadOnly(spec.Kind) && !tasks.ReadOnly(t.Kind) {
			writeError(w, http.StatusConflict, fmt.Sprintf("task %s (backupctl %s) is still running; wait for it or cancel it", t.ID, strings.Join(t.Argv, " ")))
			return
		}
	}
	if !tasks.ReadOnly(spec.Kind) {
		if holder := s.lockBusy(); holder != nil {
			writeLockBusy(w, holder, "")
			return
		}
	}
	if active >= maxActiveTasks {
		writeError(w, http.StatusConflict, fmt.Sprintf("%d tasks are already running", active))
		return
	}
	if err := s.tasks.Create(spec); err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	argv := strings.Join(tasks.Argv(spec), " ")
	if err := s.executor.Launch(spec.ID, s.tasks.LogPath(spec.ID)); err != nil {
		// Record the failure so the task does not show as starting.
		_ = s.tasks.WriteResult(spec.ID, tasks.Result{ExitCode: 1, FinishedAt: s.now()})
		s.audit.Record(client, "task.start-failed", spec.ID+" backupctl "+argv+": "+err.Error())
		writeErrorFrom(w, http.StatusBadGateway, "cannot start the task: ", err)
		return
	}
	s.audit.Record(client, "task.start", spec.ID+" backupctl "+argv)
	if err := s.tasks.Prune(keepTasks, maxTaskAge); err != nil {
		s.log.Printf("cannot prune old tasks: %v", err)
	}
	info, err := s.tasks.Load(spec.ID)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

// loadTask writes the error response itself and returns ok=false.
func (s *Server) loadTask(w http.ResponseWriter, r *http.Request) (tasks.Info, bool) {
	id := r.PathValue("id")
	if !tasks.ValidID(id) {
		writeError(w, http.StatusNotFound, "no such task")
		return tasks.Info{}, false
	}
	info, err := s.tasks.Load(id)
	if errs.Is(err, errs.NotFound) {
		writeError(w, http.StatusNotFound, "no such task")
		return tasks.Info{}, false
	}
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return tasks.Info{}, false
	}
	return info, true
}

func (s *Server) handleTaskGet(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	if info, ok := s.loadTask(w, r); ok {
		writeJSON(w, http.StatusOK, info)
	}
}

// taskLog is GET /api/tasks/{id}/log?offset=N. Done is set once the task
// has ended and the chunk reaches the end of the log.
type taskLog struct {
	tasks.LogChunk
	Status tasks.Status `json:"status"`
	Done   bool         `json:"done"`
}

func (s *Server) handleTaskLog(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	info, ok := s.loadTask(w, r)
	if !ok {
		return
	}
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	chunk, err := s.tasks.ReadLog(info.ID, offset, maxLogChunk)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	writeJSON(w, http.StatusOK, taskLog{LogChunk: chunk, Status: info.Status, Done: !info.Active() && chunk.Offset >= chunk.Size})
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	info, ok := s.loadTask(w, r)
	if !ok {
		return
	}
	if !info.Active() {
		writeError(w, http.StatusConflict, "the task has already ended")
		return
	}
	if s.executor == nil {
		writeError(w, http.StatusServiceUnavailable, s.executorProblem)
		return
	}
	if err := s.tasks.RequestCancel(info.ID); err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	client := clientAddress(r)
	if err := s.executor.Cancel(info.ID, info.PID); err != nil {
		s.audit.Record(client, "task.cancel-failed", info.ID+": "+err.Error())
		writeErrorFrom(w, http.StatusBadGateway, "cannot cancel the task: ", err)
		return
	}
	s.audit.Record(client, "task.cancel", info.ID)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > 1000 {
		limit = 200
	}
	entries, err := s.audit.Recent(limit)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// lockHolderDetail formats a non-nil HolderInfo as " (PID ... since ...)",
// omitting zero PID or empty start time.
func lockHolderDetail(holder *lock.HolderInfo) string {
	if holder == nil {
		return ""
	}
	switch {
	case holder.PID > 0 && holder.Started != "":
		return fmt.Sprintf(" (PID %d since %s)", holder.PID, holder.Started)
	case holder.PID > 0:
		return fmt.Sprintf(" (PID %d)", holder.PID)
	case holder.Started != "":
		return fmt.Sprintf(" (since %s)", holder.Started)
	default:
		return ""
	}
}

// lockBusy returns the holder of the global lock, or nil when it is free.
// A writer task would otherwise wait for it (backup waits for hours behind
// a running backup) while blocking every other writer task.
func (s *Server) lockBusy() *lock.HolderInfo {
	c, err := s.loadConfig()
	if err != nil {
		return nil // the task itself reports the broken config
	}
	holder, err := s.lockHolder(str(c["lock_file"]))
	if err != nil {
		return nil
	}
	return holder
}

// lockBusyMessage describes a held global lock; extra (" and reads this
// file") goes before the advice to retry.
func lockBusyMessage(holder *lock.HolderInfo, extra string) string {
	return "a backup, check or maintenance is running" + lockHolderDetail(holder) + extra + "; try again when it has finished"
}

// writeLockBusy answers 409 with lock_busy and, when known, the holder, so
// the browser can tell a held lock from other conflicts.
func writeLockBusy(w http.ResponseWriter, holder *lock.HolderInfo, extra string) {
	body := map[string]any{"error": lockBusyMessage(holder, extra), "lock_busy": true}
	if holder != nil {
		body["lock"] = LockInfo{PID: holder.PID, Started: holder.Started}
	}
	writeJSON(w, http.StatusConflict, body)
}

// cancelChildTasks ends the tasks of the child executor when the server
// stops: they are its children, so without this they would be orphaned
// (run by hand) or killed without cleanup (under the systemd unit). Waits
// up to timeout for them to finish.
func (s *Server) cancelChildTasks(timeout time.Duration) {
	if s.executor == nil || s.executor.SurvivesRestart() {
		return
	}
	list, err := s.tasks.List()
	if err != nil {
		return
	}
	var active []tasks.Info
	for _, t := range list {
		if t.Active() && t.PID > 0 {
			_ = s.tasks.RequestCancel(t.ID)
			if err := s.executor.Cancel(t.ID, t.PID); err == nil {
				s.audit.Record("server", "task.cancel", t.ID+" (server shutdown)")
				active = append(active, t)
			}
		}
	}
	deadline := time.Now().Add(timeout)
	for _, t := range active {
		for time.Now().Before(deadline) {
			if info, err := s.tasks.Load(t.ID); err != nil || !info.Active() {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}
