package web

import (
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/version"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// sessionInfo is the session the browser may know about: its CSRF token
// and when it ends, for the sign-out warning.
type sessionInfo struct {
	CSRF               string    `json:"csrf"`
	IdleExpiresAt      time.Time `json:"idle_expires_at"`
	AbsoluteExpiresAt  time.Time `json:"absolute_expires_at"`
	IdleTimeoutSeconds int       `json:"idle_timeout_seconds"`
	Version            string    `json:"version"`
	// Now is the server's clock, so the browser can show the countdown
	// without trusting its own clock. The server alone decides expiry.
	Now time.Time `json:"now"`
}

func (s *Server) info(session auth.Session) sessionInfo {
	return sessionInfo{
		CSRF:               session.CSRF,
		IdleExpiresAt:      session.IdleExpires(s.settings.Idle),
		AbsoluteExpiresAt:  session.AbsoluteExpires(s.settings.MaxAge),
		IdleTimeoutSeconds: int(s.settings.Idle / time.Second),
		Version:            version.Version,
		Now:                s.sessions.Now(),
	}
}

type loginRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	identity, ok := s.checkPassword(w, r, func() (string, error) {
		err := decodeJSON(r, &req)
		return req.Password, err
	}, "login")
	if !ok {
		return
	}
	s.factorsMu.Lock()
	factors, ok := s.loadFactors(w)
	s.factorsMu.Unlock()
	if !ok {
		return
	}
	if factors.TOTP != nil {
		s.secondStep(w, r, identity)
		return
	}
	s.startSession(w, r, identity, "login")
}

// checkPassword verifies the administrator password that password()
// decodes from the request (a wrong one is 401 for the sign-in and 403
// when a signed-in user confirms an action: the browser treats a 401 as
// an ended session), with the throttle checked before the request
// is read and the PBKDF2 work done one request at a time. On failure it
// has written the response (and recorded "ACTION.failed" for a wrong
// password).
func (s *Server) checkPassword(w http.ResponseWriter, r *http.Request, password func() (string, error), action string) (auth.Identity, bool) {
	client := clientAddress(r)
	s.verify.Lock()
	defer s.verify.Unlock()
	if ok, wait := s.throttle.Allowed(client); !ok {
		seconds := int(math.Ceil(wait.Seconds()))
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many wrong passwords; try again in %d seconds", seconds))
		return auth.Identity{}, false
	}
	given, err := password()
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return auth.Identity{}, false
	}
	if !s.password.Exists() {
		writeError(w, http.StatusServiceUnavailable, "no administrator password is set; run: sudo backupctl web passwd")
		return auth.Identity{}, false
	}
	hash, identity, err := s.password.Read()
	if err != nil {
		s.log.Printf("cannot read the password file: %v", err)
		writeError(w, http.StatusInternalServerError, "the password file is unreadable or unsafe; see the server log")
		return auth.Identity{}, false
	}
	ok, err := auth.VerifyPassword(hash, given)
	if err != nil {
		s.log.Printf("invalid password file: %v", err)
		writeError(w, http.StatusInternalServerError, "the password file is invalid; run: sudo backupctl web passwd")
		return auth.Identity{}, false
	}
	if !ok {
		s.throttle.Failure(client)
		s.audit.Record(client, action+".failed", "")
		status := http.StatusForbidden
		if action == "login" {
			status = http.StatusUnauthorized
		}
		writeError(w, status, "wrong password")
		return auth.Identity{}, false
	}
	s.throttle.Success(client)
	return identity, true
}

type passwordChange struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handlePasswordChange is POST /api/password. Every session ends (the
// password file's identity changes); this browser gets a new one.
func (s *Server) handlePasswordChange(w http.ResponseWriter, r *http.Request, _ string, session auth.Session) {
	var req passwordChange
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	if !s.accountAuth(w, r, session, req.Current, "password.change") {
		return
	}
	if req.Current != "" && req.New == req.Current {
		writeError(w, http.StatusUnprocessableEntity, "the new password is the current one")
		return
	}
	if req.Current == "" {
		if hash, _, err := s.password.Read(); err == nil {
			if same, _ := auth.VerifyPassword(hash, req.New); same {
				writeError(w, http.StatusUnprocessableEntity, "the new password is the current one")
				return
			}
		}
	}
	if err := s.password.Write(req.New); err != nil {
		if errs.Is(err, errs.Invalid) {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		s.log.Printf("cannot write the password file: %v", err)
		writeError(w, http.StatusInternalServerError, "cannot write the password file; see the server log")
		return
	}
	identity, err := s.password.Identity()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	id, session := s.sessions.Create(identity)
	s.setCookie(w, r, id)
	s.audit.Record(clientAddress(r), "password.change", "")
	writeJSON(w, http.StatusOK, s.info(session))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	s.sessions.Delete(id)
	s.clearCookie(w, r)
	s.audit.Record(clientAddress(r), "logout", "")
	w.WriteHeader(http.StatusNoContent)
}

// handleSession returns the session (GET /api/session) or extends it
// (POST /api/session/refresh: authed already counted it as activity).
func (s *Server) handleSession(w http.ResponseWriter, _ *http.Request, _ string, session auth.Session) {
	writeJSON(w, http.StatusOK, s.info(session))
}
