package web

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/flier268/homelab-backup/internal/web/auth"
)

const (
	// maxBody bounds every request body; config files are far smaller.
	maxBody = 1 << 20
	// maxLoginBody bounds the sign-in request.
	maxLoginBody = 16 << 10
	// pollHeader marks background requests that must not count as user
	// activity for the idle timeout.
	pollHeader = "X-HB-Poll"
	csrfHeader = "X-CSRF-Token"
)

// contentSecurityPolicy allows only the server's own scripts and data.
// Element Plus sets inline styles, hence style-src 'unsafe-inline'.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// secure wraps every request: security headers, the Host check (against
// DNS rebinding), the body limit, and the Origin check for requests that
// change something.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if s.settings.TLS() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		if !s.hostAllowed(r.Host) {
			writeError(w, http.StatusMisdirectedRequest, "unexpected Host header; add it to trusted_hosts in web.yaml if it is yours")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !sameOrigin(r) {
				writeError(w, http.StatusForbidden, "cross-origin request refused")
				return
			}
			if r.ContentLength != 0 && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "requests must be JSON")
				return
			}
		}
		limit := int64(maxBody)
		if r.URL.Path == "/api/login" {
			limit = maxLoginBody
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// hostAllowed accepts the listen address, the loopback names on its port
// and trusted_hosts (with or without port).
func (s *Server) hostAllowed(host string) bool {
	host = strings.ToLower(host)
	listenHost, port, _ := net.SplitHostPort(s.settings.Listen)
	allowed := []string{
		net.JoinHostPort(strings.ToLower(listenHost), port),
		"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port,
	}
	for _, t := range s.settings.TrustedHosts {
		allowed = append(allowed, t)
		if _, _, err := net.SplitHostPort(t); err != nil {
			allowed = append(allowed, net.JoinHostPort(t, port))
		}
	}
	for _, a := range allowed {
		if host == a {
			return true
		}
	}
	return false
}

// sameOrigin refuses a state-changing request a browser sends from another
// site: Sec-Fetch-Site must be same-origin (or none, typed by the user),
// else Origin must name this host. Requests without either header (curl)
// pass; they still need a session and its CSRF token.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	_, rest, ok := strings.Cut(origin, "://")
	return ok && strings.EqualFold(rest, r.Host)
}

type sessionKey struct{}

// sessionHandler is an API handler that runs with a valid session.
type sessionHandler func(w http.ResponseWriter, r *http.Request, id string, session auth.Session)

// authed requires a valid session cookie and, unless the method is GET,
// the session's CSRF token in X-CSRF-Token. Requests with X-HB-Poll: 1 do
// not extend the idle timeout.
func (s *Server) authed(next sessionHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(s.cookieName())
		if err != nil {
			writeError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		identity, err := s.password.Identity()
		if err != nil {
			writeError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		touch := r.Header.Get(pollHeader) != "1"
		session, ok := s.sessions.Get(cookie.Value, identity, touch)
		if !ok {
			s.clearCookie(w)
			writeError(w, http.StatusUnauthorized, "the session has ended; sign in again")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !auth.CSRFMatches(session, r.Header.Get(csrfHeader)) {
			writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)), cookie.Value, session)
	})
}

// cookieName uses the __Host- prefix with TLS, which binds the cookie to
// this exact origin.
func (s *Server) cookieName() string {
	if s.settings.TLS() {
		return "__Host-hb_session"
	}
	return "hb_session"
}

func (s *Server) setCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: id, Path: "/",
		HttpOnly: true, Secure: s.settings.TLS(), SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.settings.TLS(), SameSite: http.SameSiteStrictMode,
	})
}
