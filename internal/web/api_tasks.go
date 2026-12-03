package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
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
		writeError(w, http.StatusInternalServerError, err.Error())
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

func (s *Server) handleTaskCreate(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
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
		DryRun: req.DryRun, CreatedAt: now, Client: client}
	if err := spec.Check(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	list, err := s.tasks.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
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
	if active >= maxActiveTasks {
		writeError(w, http.StatusConflict, fmt.Sprintf("%d tasks are already running", active))
		return
	}
	if err := s.tasks.Create(spec); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	argv := strings.Join(tasks.Argv(spec), " ")
	if err := s.executor.Launch(spec.ID, s.tasks.LogPath(spec.ID)); err != nil {
		// Record the failure so the task does not show as starting.
		_ = s.tasks.WriteResult(spec.ID, tasks.Result{ExitCode: 1, FinishedAt: s.now()})
		s.audit.Record(client, "task.start-failed", spec.ID+" backupctl "+argv+": "+err.Error())
		writeError(w, http.StatusBadGateway, "cannot start the task: "+err.Error())
		return
	}
	s.audit.Record(client, "task.start", spec.ID+" backupctl "+argv)
	if err := s.tasks.Prune(keepTasks, maxTaskAge); err != nil {
		s.log.Printf("cannot prune old tasks: %v", err)
	}
	info, err := s.tasks.Load(spec.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	client := clientAddress(r)
	if err := s.executor.Cancel(info.ID, info.PID); err != nil {
		s.audit.Record(client, "task.cancel-failed", info.ID+": "+err.Error())
		writeError(w, http.StatusBadGateway, "cannot cancel the task: "+err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}
