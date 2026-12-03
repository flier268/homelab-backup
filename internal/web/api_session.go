package web

import (
	"fmt"
	"math"
	"net/http"
	"time"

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
}

func (s *Server) info(session auth.Session) sessionInfo {
	return sessionInfo{
		CSRF:               session.CSRF,
		IdleExpiresAt:      session.IdleExpires(s.settings.Idle),
		AbsoluteExpiresAt:  session.AbsoluteExpires(s.settings.MaxAge),
		IdleTimeoutSeconds: int(s.settings.Idle / time.Second),
		Version:            version.Version,
	}
}

type loginRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	s.verify.Lock()
	defer s.verify.Unlock()
	if ok, wait := s.throttle.Allowed(client); !ok {
		seconds := int(math.Ceil(wait.Seconds()))
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many wrong passwords; try again in %d seconds", seconds))
		return
	}
	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"password\": \"...\"}")
		return
	}
	if !s.password.Exists() {
		writeError(w, http.StatusServiceUnavailable, "no administrator password is set; run: sudo backupctl web passwd")
		return
	}
	hash, identity, err := s.password.Read()
	if err != nil {
		s.log.Printf("cannot read the password file: %v", err)
		writeError(w, http.StatusInternalServerError, "the password file is unreadable or unsafe; see the server log")
		return
	}
	ok, err := auth.VerifyPassword(hash, req.Password)
	if err != nil {
		s.log.Printf("invalid password file: %v", err)
		writeError(w, http.StatusInternalServerError, "the password file is invalid; run: sudo backupctl web passwd")
		return
	}
	if !ok {
		s.throttle.Failure(client)
		s.log.Printf("sign-in failed from %s", client)
		writeError(w, http.StatusUnauthorized, "wrong password")
		return
	}
	s.throttle.Success(client)
	id, session := s.sessions.Create(identity)
	s.setCookie(w, id)
	s.log.Printf("signed in from %s", client)
	writeJSON(w, http.StatusOK, s.info(session))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	s.sessions.Delete(id)
	s.clearCookie(w)
	s.log.Printf("signed out from %s", clientAddress(r))
	w.WriteHeader(http.StatusNoContent)
}

// handleSession returns the session (GET /api/session) or extends it
// (POST /api/session/refresh: authed already counted it as activity).
func (s *Server) handleSession(w http.ResponseWriter, _ *http.Request, _ string, session auth.Session) {
	writeJSON(w, http.StatusOK, s.info(session))
}
