package web

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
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
	// ReauthExpiresAt is when this session's identity confirmation ends
	// (absent: not confirmed), so the browser can skip asking again.
	ReauthExpiresAt *time.Time `json:"reauth_expires_at,omitempty"`
}

func (s *Server) info(session auth.Session) sessionInfo {
	info := sessionInfo{
		CSRF:               session.CSRF,
		IdleExpiresAt:      session.IdleExpires(s.settings.Idle),
		AbsoluteExpiresAt:  session.AbsoluteExpires(s.settings.MaxAge),
		IdleTimeoutSeconds: int(s.settings.Idle / time.Second),
		Version:            version.Version,
		Now:                s.sessions.Now(),
	}
	if now := s.now(); now.Before(session.ReauthUntil) {
		until := session.ReauthUntil
		info.ReauthExpiresAt = &until
	}
	return info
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

func (s *Server) throttledPassword(w http.ResponseWriter, client string) bool {
	if ok, wait := s.throttle.Allowed(client); !ok {
		seconds := int(math.Ceil(wait.Seconds()))
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many wrong passwords; try again in %d seconds", seconds))
		return true
	}
	return false
}

// checkPassword verifies the administrator password that password()
// decodes from the request (a wrong one is 401 for the sign-in and 403
// when a signed-in user confirms an action: the browser treats a 401 as
// an ended session). The request body is read outside s.verify so a slow
// client cannot stall other checks; the throttle is checked before reading
// and again inside s.verify before PBKDF2 runs one request at a time. On
// failure it has written the response (and recorded "ACTION.failed" for a
// wrong password).
func (s *Server) checkPassword(w http.ResponseWriter, r *http.Request, password func() (string, error), action string) (auth.Identity, bool) {
	client := clientAddress(r)
	if s.throttledPassword(w, client) {
		return auth.Identity{}, false
	}
	given, err := password()
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return auth.Identity{}, false
	}
	s.verify.Lock()
	defer s.verify.Unlock()
	if s.throttledPassword(w, client) {
		return auth.Identity{}, false
	}
	if !s.password.Exists() {
		// Signing in: the server is unusable with a password (503);
		// confirming: use a passkey (409).
		status := http.StatusConflict
		if action == "login" {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]any{
			"error":       "no administrator password is set (passkeys only); confirm with a passkey, or set one: sudo backupctl web passwd",
			"no_password": true,
		})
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
			writeErrorFrom(w, http.StatusUnprocessableEntity, "", err)
			return
		}
		s.log.Printf("cannot write the password file: %v", err)
		writeError(w, http.StatusInternalServerError, "cannot write the password file; see the server log")
		return
	}
	identity, err := s.passwordIdentity()
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	id, session := s.sessions.Rotate(identity)
	s.setCookie(w, r, id)
	s.audit.Record(clientAddress(r), "password.change", "")
	writeJSON(w, http.StatusOK, s.info(session))
}

// passwordIdentity is the identity sessions are bound to: the password
// file's, or the zero identity when there is no password (passkeys only).
// Setting or removing the password changes it, which ends every session.
func (s *Server) passwordIdentity() (auth.Identity, error) {
	if _, err := os.Lstat(s.password.Path); os.IsNotExist(err) {
		return auth.Identity{}, nil
	}
	return s.password.Identity()
}

// handlePasswordRemove is POST /api/password/remove: passkeys only from
// now on. It needs a recent confirmation and at least one passkey; the
// authenticator app is turned off (it is a step after the password).
// Every session ends; this browser gets a new one.
func (s *Server) handlePasswordRemove(w http.ResponseWriter, r *http.Request, _ string, session auth.Session) {
	if !s.reauth(w, r, session, "password.remove") {
		return
	}
	if !s.password.Exists() {
		writeError(w, http.StatusConflict, "no administrator password is set")
		return
	}
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	rpID, _, _ := s.passkeySite(r)
	if !slices.ContainsFunc(factors.Passkeys, func(p auth.Passkey) bool { return rpID != "" && p.RPID == rpID }) {
		writeError(w, http.StatusConflict, "add a passkey for this host name first: without a password it is the only way to sign in")
		return
	}
	if factors.TOTP != nil {
		factors.TOTP = nil
		if !s.saveFactors(w, factors) {
			return
		}
	}
	if err := os.Remove(s.password.Path); err != nil {
		s.log.Printf("cannot remove the password file: %v", err)
		writeError(w, http.StatusInternalServerError, "cannot remove the password file; see the server log")
		return
	}
	id, fresh := s.sessions.Rotate(auth.Identity{})
	s.setCookie(w, r, id)
	s.audit.Record(clientAddress(r), "password.remove", "")
	writeJSON(w, http.StatusOK, s.info(fresh))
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
