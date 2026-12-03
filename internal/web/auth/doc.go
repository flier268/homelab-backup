// Package auth is the web UI's single-administrator authentication:
//
//   - password.go: the PBKDF2-SHA256 password hash stored in a root-only
//     file, and its verification in constant time;
//   - session.go: in-memory sessions with an idle timeout, an absolute
//     lifetime and a per-session CSRF token; only a hash of the session ID
//     is kept;
//   - throttle.go: login failure throttling per client address and
//     globally, checked before any password is hashed.
//
// Nothing here prints; the server logs.
//
// Allowed internal imports: errs, security.
package auth
