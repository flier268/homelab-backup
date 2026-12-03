// Package auth is the web UI's single-administrator authentication:
//
//   - password.go: the PBKDF2-SHA256 password hash stored in a root-only
//     file, and its verification in constant time;
//   - session.go: in-memory sessions with an idle timeout, an absolute
//     lifetime and a per-session CSRF token; only a hash of the session ID
//     is kept;
//   - throttle.go: login failure throttling per client address and
//     globally, checked before any password is hashed;
//   - totp.go: RFC 6238 one-time codes (authenticator apps) as a second
//     step after the password, each code accepted once;
//   - webauthn.go: passkey registration and sign-in checks ("none"
//     attestation, ES256, EdDSA and RS256), standard library only;
//   - factors.go: the private file holding the TOTP secret and passkeys.
//
// Nothing here prints; the server logs.
//
// Allowed internal imports: errs, security.
package auth
