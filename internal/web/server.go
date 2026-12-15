package web

import (
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/restore"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
	"github.com/flier268/homelab-backup/internal/web/tasks"
)

// Server is the web UI's HTTP handler and its state.
type Server struct {
	settings Settings
	password auth.PasswordFile
	sessions *auth.Sessions
	throttle *auth.Throttle
	static   fs.FS
	log      *log.Logger
	// verify serialises password checks: concurrent guesses cannot each
	// pass the throttle before the first failure is recorded, and the
	// PBKDF2 work stays one core at a time.
	verify sync.Mutex
	// snapshotsBusy allows one restic snapshots run at a time.
	snapshotsBusy sync.Mutex

	// Seams replaced by tests.
	run        runner.Func
	loadConfig func() (types.GlobalConfig, error)
	now        func() time.Time
	manifests  func(types.GlobalConfig, bool, func(string, error)) ([]types.ServiceManifest, error)
	// localServices is the set of service IDs with a backup.yaml below
	// services_root (manifest.LocalServices).
	localServices func(types.GlobalConfig) (map[string]bool, error)
	// reviewManifest reads a downloaded restore's _meta/backup.yaml
	// (restore.ReviewRestoredManifest).
	reviewManifest func(c types.GlobalConfig, service, restoreDir string) (restore.ManifestReview, error)
	loadState      backupstate.StateLoader
	lockHolder     func(string) (*lock.HolderInfo, error)
	resticEnv      func(types.GlobalConfig) (map[string]string, error)

	tasks    *tasks.Store
	executor tasks.Executor // nil: tasks are unavailable, see executorProblem
	// executorProblem says why tasks are unavailable.
	executorProblem string
	// taskMu serialises task creation (the one-writer-task rule).
	taskMu sync.Mutex
	audit  *Audit

	// configPath is config.yaml (config.CFG; tests use a temporary file).
	configPath string
	// writeMu serialises config file writes (read, compare, write).
	writeMu sync.Mutex
	// inventoryBusy allows one directory listing at a time.
	inventoryBusy sync.Mutex
	// The rclone wizard (one at a time) and its process seams.
	wizMu          sync.Mutex
	wiz            *rcloneWizard
	startRcd       func(dir string) (rcCall, func(), error)
	startAuthorize func(dir string, args []string) (rcloneAuth, error)
	// defaultLock is the global lock when config.yaml cannot be read.
	defaultLock string

	// Sign-in factors besides the password (TOTP, passkeys): the file
	// next to the password file, its read-modify-write lock, and the
	// short-lived ceremony state.
	factorsPath string
	factorsMu   sync.Mutex
	mfa         *mfaState

	// certs serves the TLS certificate (nil without TLS and in tests).
	certs *certReloader
}

// NewServer returns a server for settings, the password file at
// passwordPath and the web app in static. Log lines (sign-ins and
// failures) go to logOut.
func NewServer(settings Settings, passwordPath string, static fs.FS, logOut io.Writer) *Server {
	s := &Server{
		settings:   settings,
		password:   auth.PasswordFile{Path: passwordPath},
		sessions:   auth.NewSessions(settings.Idle, settings.MaxAge),
		throttle:   auth.NewThrottle(),
		static:     static,
		log:        log.New(logOut, "web: ", 0),
		run:        runner.Run,
		loadConfig: loadConfig,
		now:        time.Now,
		manifests:  manifest.Manifests,
		// The snapshot list marks snapshots whose service lost its backup.yaml.
		localServices:  manifest.LocalServices,
		reviewManifest: restore.ReviewRestoredManifest,
		loadState:      backupstate.LoadState,
		lockHolder:     lock.Holder,
		resticEnv:      restic.Env,
		tasks:          tasks.NewStore(filepath.Join(StateDir, "tasks")),

		executorProblem: "this server was started without a task executor",
		configPath:      config.CFG,
		defaultLock:     defaultLockFile(),
		startRcd:        startRcd,
		startAuthorize:  startAuthorize,
		factorsPath:     filepath.Join(filepath.Dir(passwordPath), "factors.json"),
		mfa:             newMFAState(),
	}
	s.audit = &Audit{Path: filepath.Join(StateDir, "audit.log"), Log: s.log, Now: func() time.Time { return s.now() }}
	return s
}

// SetClock replaces time.Now in the sessions and throttle (tests).
func (s *Server) SetClock(now func() time.Time) {
	s.sessions.Now = now
	s.throttle.Now = now
	s.now = now
	s.tasks.Now = now
}

// SetExecutor enables tasks with e.
func (s *Server) SetExecutor(e tasks.Executor) { s.executor = e }

// Handler returns the complete handler: security middleware around the
// API and the web app.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/login/totp", s.handleLoginTOTP)
	mux.HandleFunc("GET /api/login/methods", s.handleLoginMethods)
	mux.HandleFunc("POST /api/login/passkey/options", s.handlePasskeyLoginOptions)
	mux.HandleFunc("POST /api/login/passkey", s.handlePasskeyLogin)
	mux.Handle("POST /api/reauth", s.authed(s.handleReauth))
	mux.Handle("POST /api/reauth/passkey/options", s.authed(s.handleReauthPasskeyOptions))
	mux.Handle("POST /api/reauth/passkey", s.authed(s.handleReauthPasskey))
	mux.Handle("POST /api/password/remove", s.authed(s.handlePasswordRemove))
	mux.Handle("GET /api/mfa", s.authed(s.handleMFA))
	mux.Handle("POST /api/mfa/totp/setup", s.authed(s.handleTOTPSetup))
	mux.Handle("POST /api/mfa/totp/enable", s.authed(s.handleTOTPEnable))
	mux.Handle("POST /api/mfa/totp/disable", s.authed(s.handleTOTPDisable))
	mux.Handle("POST /api/mfa/passkeys/options", s.authed(s.handlePasskeyOptions))
	mux.Handle("POST /api/mfa/passkeys", s.authed(s.handlePasskeyAdd))
	mux.Handle("POST /api/mfa/passkeys/{id}/remove", s.authed(s.handlePasskeyRemove))
	mux.Handle("POST /api/logout", s.authed(s.handleLogout))
	mux.Handle("GET /api/session", s.authed(s.handleSession))
	mux.Handle("POST /api/session/refresh", s.authed(s.handleSession))
	mux.Handle("GET /api/dashboard", s.authed(func(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
		writeJSON(w, http.StatusOK, s.dashboard(s.now()))
	}))
	mux.Handle("GET /api/snapshots", s.authed(s.handleSnapshots))
	mux.Handle("GET /api/tasks", s.authed(s.handleTaskList))
	mux.Handle("POST /api/tasks", s.authed(s.handleTaskCreate))
	mux.Handle("GET /api/tasks/{id}", s.authed(s.handleTaskGet))
	mux.Handle("GET /api/tasks/{id}/log", s.authed(s.handleTaskLog))
	mux.Handle("POST /api/tasks/{id}/cancel", s.authed(s.handleTaskCancel))
	mux.Handle("POST /api/timers/{unit}", s.authed(s.handleTimer))
	mux.Handle("GET /api/audit", s.authed(s.handleAudit))
	mux.Handle("GET /api/config", s.authed(s.handleConfigGet))
	mux.Handle("PUT /api/config", s.authed(s.handleConfigPut))
	mux.Handle("GET /api/manifests", s.authed(s.handleManifestList))
	mux.Handle("GET /api/manifest", s.authed(s.handleManifestGet))
	mux.Handle("PUT /api/manifest", s.authed(s.handleManifestPut))
	mux.Handle("PUT /api/manifest/schedule", s.authed(s.handleScheduleEdit))
	mux.Handle("POST /api/schedule/preview", s.authed(s.handleCronPreview))
	mux.Handle("POST /api/password", s.authed(s.handlePasswordChange))
	mux.Handle("GET /api/storage", s.authed(s.handleStorage))
	mux.Handle("GET /api/inventory", s.authed(s.handleInventory))
	mux.Handle("GET /api/compose", s.authed(s.handleCompose))
	mux.Handle("GET /api/restores", s.authed(s.handleRestores))
	mux.Handle("GET /api/restores/{service}/{id}/manifest", s.authed(s.handleRestoreManifest))
	mux.Handle("GET /api/units/{unit}/log", s.authed(s.handleUnitLog))
	mux.Handle("GET /api/rclone/providers", s.authed(s.handleRcloneProviders))
	mux.Handle("GET /api/rclone/wizard", s.authed(s.handleWizardGet))
	mux.Handle("POST /api/rclone/wizard", s.authed(s.handleWizardStart))
	mux.Handle("DELETE /api/rclone/wizard", s.authed(s.handleWizardCancel))
	mux.Handle("POST /api/rclone/wizard/answer", s.authed(s.handleWizardAnswer))
	mux.Handle("POST /api/rclone/wizard/callback", s.authed(s.handleWizardCallback))
	mux.Handle("POST /api/rclone/wizard/finish", s.authed(s.handleWizardFinish))
	mux.Handle("PUT /api/storage/restic-password", s.authed(s.handleResticPassword))
	mux.Handle("PUT /api/storage/env", s.authed(s.handleEnvFile))
	mux.Handle("PUT /api/storage/rclone", s.authed(s.handleRcloneConfig))
	mux.Handle("GET /api/notifications", s.authed(s.handleNotifications))
	mux.Handle("POST /api/notifications/test", s.authed(s.handleWebhookDraftTest))
	mux.Handle("POST /api/notifications/healthchecks/test", s.authed(s.handleHealthchecksTest))
	mux.Handle("PUT /api/notifications/healthchecks", s.authed(s.handleHealthchecksSave))
	mux.Handle("DELETE /api/notifications/healthchecks", s.authed(s.handleHealthchecksDelete))
	mux.Handle("POST /api/notifications/webhooks", s.authed(s.handleWebhookCreate))
	mux.Handle("PUT /api/notifications/webhooks/{name}", s.authed(s.handleWebhookUpdate))
	mux.Handle("DELETE /api/notifications/webhooks/{name}", s.authed(s.handleWebhookDelete))
	mux.Handle("POST /api/notifications/webhooks/{name}/test", s.authed(s.handleWebhookTest))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such API endpoint")
	})
	mux.Handle("/", s.staticHandler())
	return s.secure(mux)
}

// apiError is the JSON body of every API error.
type apiError struct {
	Error string `json:"error"`
	Remediation
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, apiError{Error: message})
}

// writeErrorFrom is writeError for prefix+err, with err's suggested fix
// (suggested_command / suggested_action) so the web UI can show it.
func writeErrorFrom(w http.ResponseWriter, status int, prefix string, err error) {
	writeJSON(w, status, apiError{Error: prefix + err.Error(), Remediation: remediationOf(err)})
}

// decodeJSON reads a JSON request body into v; unknown fields are refused.
func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// clientAddress is the address throttling and logs use.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return strings.ToLower(host)
}

func defaultLockFile() string {
	for _, d := range config.Defaults {
		if d.Key == "lock_file" {
			return d.Value
		}
	}
	panic("config.Defaults has no lock_file")
}
