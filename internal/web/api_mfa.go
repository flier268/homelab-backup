package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/web/auth"
)

// Sign-in factors besides the password:
//
//   - TOTP (an authenticator app, set up by scanning a QR code) is a
//     second step: with it on, the right password returns a short-lived
//     ticket instead of a session, and POST /api/login/totp exchanges the
//     ticket and a code for the session.
//   - Passkeys (WebAuthn with user verification) sign in on their own,
//     without the password. With a passkey the password can be removed
//     (POST /api/password/remove); identity confirmations then use a
//     passkey (POST /api/reauth/passkey). A passkey belongs to the host name it was
//     created on (localhost, or the reverse proxy's domain); IP addresses
//     cannot have passkeys.
//
// Adding or removing a factor needs the password again and ends the other
// sessions. Lost factors are reset on the host: backupctl web 2fa reset.

const (
	ticketLifetime    = 5 * time.Minute
	ticketAttempts    = 5
	challengeLifetime = 2 * time.Minute
	totpSetupLifetime = 10 * time.Minute
	// Bounds of the in-memory stores (sign-in attempts are unauthenticated).
	maxTickets    = 64
	maxChallenges = 256
	maxPasskeys   = 20
)

type loginTicket struct {
	client   string
	identity auth.Identity
	expires  time.Time
	attempts int
}

// Passkey ceremonies; a challenge is good for its own kind only.
const (
	ceremonySignIn   = "sign-in"
	ceremonyRegister = "register"
	ceremonyConfirm  = "confirm" // POST /api/reauth/passkey
)

type passkeyChallenge struct {
	kind    string
	session [32]byte // the session a registration or confirmation belongs to
	user    string   // the WebAuthn user handle a registration uses
	expires time.Time
}

type totpSetup struct {
	secret  string
	expires time.Time
}

// mfaState is the short-lived state of sign-in and enrolment ceremonies.
type mfaState struct {
	mu         sync.Mutex
	tickets    map[[32]byte]*loginTicket
	challenges map[string]passkeyChallenge
	setups     map[[32]byte]totpSetup
}

func newMFAState() *mfaState {
	return &mfaState{tickets: map[[32]byte]*loginTicket{}, challenges: map[string]passkeyChallenge{}, setups: map[[32]byte]totpSetup{}}
}

func (m *mfaState) pruneLocked(now time.Time) {
	for k, t := range m.tickets {
		if !now.Before(t.expires) {
			delete(m.tickets, k)
		}
	}
	for k, c := range m.challenges {
		if !now.Before(c.expires) {
			delete(m.challenges, k)
		}
	}
	for k, t := range m.setups {
		if !now.Before(t.expires) {
			delete(m.setups, k)
		}
	}
}

func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func digest(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// factorsFile sits next to the password file.
func (s *Server) factorsFile() auth.FactorsFile {
	return auth.FactorsFile{Path: s.factorsPath}
}

func (s *Server) loadFactors(w http.ResponseWriter) (auth.Factors, bool) {
	f, err := s.factorsFile().Load()
	if err != nil {
		s.log.Printf("cannot read the sign-in factors: %v", err)
		writeError(w, http.StatusInternalServerError, "the sign-in factors file is unreadable or unsafe; see the server log (reset: sudo backupctl web 2fa reset)")
		return auth.Factors{}, false
	}
	return f, true
}

func (s *Server) saveFactors(w http.ResponseWriter, f auth.Factors) bool {
	if err := s.factorsFile().Save(f); err != nil {
		s.log.Printf("cannot write the sign-in factors: %v", err)
		writeError(w, http.StatusInternalServerError, "cannot write the sign-in factors; see the server log")
		return false
	}
	return true
}

// passkeySite returns the WebAuthn RP ID and origin of this request, or
// why passkeys cannot work here: "ip-address" (RP IDs are host names) or
// "insecure" (WebAuthn needs HTTPS, except on localhost).
func (s *Server) passkeySite(r *http.Request) (rpID, origin, problem string) {
	host := strings.ToLower(r.Host)
	name, port, err := net.SplitHostPort(host)
	if err != nil {
		name, port = host, ""
	}
	name = strings.TrimSuffix(strings.Trim(name, "[]"), ".")
	if net.ParseIP(name) != nil {
		return "", "", "ip-address"
	}
	scheme := "http"
	if s.https(r) {
		scheme = "https"
	}
	if scheme == "http" && name != "localhost" && !strings.HasSuffix(name, ".localhost") {
		return "", "", "insecure"
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	origin = scheme + "://" + name
	if port != "" {
		origin += ":" + port
	}
	return name, origin, ""
}

// throttled answers 429 when client is locked out of sign-in attempts.
func (s *Server) throttled(w http.ResponseWriter, client string) bool {
	if ok, wait := s.throttle.Allowed(client); !ok {
		seconds := int(math.Ceil(wait.Seconds()))
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many failed attempts; try again in %d seconds", seconds))
		return true
	}
	return false
}

// startSession signs the browser in.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, identity auth.Identity, action string) {
	id, session := s.sessions.Create(identity)
	s.setCookie(w, r, id)
	s.audit.Record(clientAddress(r), action, "")
	writeJSON(w, http.StatusOK, s.info(session))
}

// secondStep answers a correct password when TOTP is on: a ticket for
// POST /api/login/totp instead of a session.
func (s *Server) secondStep(w http.ResponseWriter, r *http.Request, identity auth.Identity) {
	ticket := token()
	now := s.now()
	s.mfa.mu.Lock()
	s.mfa.pruneLocked(now)
	if len(s.mfa.tickets) >= maxTickets {
		s.mfa.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "too many sign-ins in progress; try again shortly")
		return
	}
	s.mfa.tickets[digest(ticket)] = &loginTicket{client: clientAddress(r), identity: identity, expires: now.Add(ticketLifetime)}
	s.mfa.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"second_factor": "totp", "ticket": ticket})
}

type totpLogin struct {
	Ticket string `json:"ticket"`
	Code   string `json:"code"`
}

// handleLoginTOTP is POST /api/login/totp.
func (s *Server) handleLoginTOTP(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	if s.throttled(w, client) {
		return
	}
	var req totpLogin
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	key := digest(req.Ticket)
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	if s.throttled(w, client) {
		return
	}
	now := s.now()
	s.mfa.mu.Lock()
	s.mfa.pruneLocked(now)
	ticket := s.mfa.tickets[key]
	validTicket := ticket != nil && ticket.client == client && now.Before(ticket.expires) && ticket.attempts < ticketAttempts
	var expectedIdentity auth.Identity
	if validTicket {
		expectedIdentity = ticket.identity
	}
	s.mfa.mu.Unlock()
	if !validTicket {
		writeError(w, http.StatusUnauthorized, "the sign-in has expired; enter the password again")
		return
	}
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	identity, err := s.password.Identity()
	if factors.TOTP == nil || err != nil || identity != expectedIdentity {
		s.dropTicket(key)
		writeError(w, http.StatusUnauthorized, "the sign-in has expired; enter the password again")
		return
	}
	step, ok := auth.VerifyTOTP(factors.TOTP.Secret, req.Code, now, factors.TOTP.LastStep)
	if !ok {
		s.throttle.Failure(client)
		s.audit.Record(client, "login.totp.failed", "")
		s.mfa.mu.Lock()
		if current := s.mfa.tickets[key]; current != nil {
			current.attempts++
			if current.attempts >= ticketAttempts {
				delete(s.mfa.tickets, key)
			}
		}
		s.mfa.mu.Unlock()
		writeError(w, http.StatusUnauthorized, "wrong code")
		return
	}
	s.dropTicket(key)
	factors.TOTP.LastStep = step
	if !s.saveFactors(w, factors) {
		return
	}
	s.throttle.Success(client)
	s.startSession(w, r, identity, "login.totp")
}

func (s *Server) dropTicket(key [32]byte) {
	s.mfa.mu.Lock()
	delete(s.mfa.tickets, key)
	s.mfa.mu.Unlock()
}

// handleLoginMethods is GET /api/login/methods (before signing in):
// whether a passkey can sign in on this host name, and whether a
// password is set at all.
func (s *Server) handleLoginMethods(w http.ResponseWriter, r *http.Request) {
	rpID, _, problem := s.passkeySite(r)
	factors, err := s.factorsFile().Load()
	available := false
	if err == nil && problem == "" {
		available = slices.ContainsFunc(factors.Passkeys, func(p auth.Passkey) bool { return p.RPID == rpID })
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkey": available, "password": s.password.Exists()})
}

// newChallenge issues a single-use WebAuthn challenge.
func (s *Server) newChallenge(w http.ResponseWriter, c passkeyChallenge) (string, bool) {
	challenge := token()
	now := s.now()
	c.expires = now.Add(challengeLifetime)
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	s.mfa.pruneLocked(now)
	if len(s.mfa.challenges) >= maxChallenges {
		writeError(w, http.StatusTooManyRequests, "too many passkey requests in progress; try again shortly")
		return "", false
	}
	s.mfa.challenges[challenge] = c
	return challenge, true
}

// takeChallenge consumes challenge if it is live, of kind, and (except
// for signing in) issued to session.
func (s *Server) takeChallenge(challenge, kind string, session [32]byte) (passkeyChallenge, bool) {
	now := s.now()
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	c, ok := s.mfa.challenges[challenge]
	delete(s.mfa.challenges, challenge)
	return c, ok && now.Before(c.expires) && c.kind == kind && (kind == ceremonySignIn || c.session == session)
}

// handlePasskeyLoginOptions is POST /api/login/passkey/options: the
// options for navigator.credentials.get (discoverable credentials).
func (s *Server) handlePasskeyLoginOptions(w http.ResponseWriter, r *http.Request) {
	if s.throttled(w, clientAddress(r)) {
		return
	}
	rpID, _, problem := s.passkeySite(r)
	if problem != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "passkeys cannot be used at this address", "passkey_problem": problem})
		return
	}
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	allow := allowedPasskeys(factors, rpID)
	if len(allow) == 0 {
		writeError(w, http.StatusConflict, "no passkey is registered for this host name")
		return
	}
	challenge, ok := s.newChallenge(w, passkeyChallenge{kind: ceremonySignIn})
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":        challenge,
		"rpId":             rpID,
		"timeout":          challengeLifetime.Milliseconds(),
		"userVerification": "required",
		"allowCredentials": allow,
	})
}

// allowedPasskeys lists the passkeys registered for rpID, so the browser
// offers only those (not ones left over from an earlier installation).
// For one administrator the IDs are no secret worth hiding.
func allowedPasskeys(factors auth.Factors, rpID string) []map[string]string {
	allow := []map[string]string{}
	for _, p := range factors.Passkeys {
		if p.RPID == rpID {
			allow = append(allow, map[string]string{"type": "public-key", "id": p.ID})
		}
	}
	return allow
}

type passkeyLogin struct {
	Challenge         string `json:"challenge"`
	ID                string `json:"id"`
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
}

func b64url(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// verifyPasskey checks an assertion against the passkeys of this host
// name and records its use. On failure it has answered and counted the
// failure for the throttle: 401 when signing in, 403 when a signed-in
// session confirms (a 401 would end the session in the browser).
func (s *Server) verifyPasskey(w http.ResponseWriter, r *http.Request, req passkeyLogin, action string) bool {
	client := clientAddress(r)
	refused := http.StatusUnauthorized
	if action != "login.passkey" {
		refused = http.StatusForbidden
	}
	clientData, err1 := b64url(req.ClientDataJSON)
	authData, err2 := b64url(req.AuthenticatorData)
	signature, err3 := b64url(req.Signature)
	if err1 != nil || err2 != nil || err3 != nil {
		writeError(w, http.StatusBadRequest, "malformed passkey response")
		return false
	}
	rpID, origin, problem := s.passkeySite(r)
	if problem != "" {
		writeError(w, http.StatusConflict, "passkeys cannot be used at this address")
		return false
	}
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	if s.throttled(w, client) {
		return false
	}
	factors, ok := s.loadFactors(w)
	if !ok {
		return false
	}
	i := slices.IndexFunc(factors.Passkeys, func(p auth.Passkey) bool { return p.ID == req.ID && p.RPID == rpID })
	if i < 0 {
		s.throttle.Failure(client)
		s.audit.Record(client, action+".failed", "unknown passkey")
		writeError(w, refused, "this passkey is not registered here")
		return false
	}
	count, err := auth.VerifyAssertion(factors.Passkeys[i], origin, req.Challenge, clientData, authData, signature)
	if err != nil {
		s.throttle.Failure(client)
		s.audit.Record(client, action+".failed", factors.Passkeys[i].Name)
		s.log.Printf("passkey from %s refused: %v", client, err)
		writeErrorFrom(w, refused, "the passkey was refused: ", err)
		return false
	}
	now := s.now()
	factors.Passkeys[i].SignCount = count
	factors.Passkeys[i].LastUsed = &now
	if !s.saveFactors(w, factors) {
		return false
	}
	s.throttle.Success(client)
	return true
}

// handlePasskeyLogin is POST /api/login/passkey.
func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	if s.throttled(w, clientAddress(r)) {
		return
	}
	var req passkeyLogin
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	if _, ok := s.takeChallenge(req.Challenge, ceremonySignIn, [32]byte{}); !ok {
		writeError(w, http.StatusUnauthorized, "the passkey request has expired; try again")
		return
	}
	if !s.verifyPasskey(w, r, req, "login.passkey") {
		return
	}
	identity, err := s.passwordIdentity()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the password file is unreadable; see the server log")
		return
	}
	s.startSession(w, r, identity, "login.passkey")
}

// handleReauthPasskeyOptions is POST /api/reauth/passkey/options: the
// options for confirming this session's identity with a passkey.
func (s *Server) handleReauthPasskeyOptions(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	if s.throttled(w, clientAddress(r)) {
		return
	}
	rpID, _, problem := s.passkeySite(r)
	if problem != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "passkeys cannot be used at this address", "passkey_problem": problem})
		return
	}
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	allow := allowedPasskeys(factors, rpID)
	if len(allow) == 0 {
		writeError(w, http.StatusConflict, "no passkey is registered for this host name")
		return
	}
	challenge, ok := s.newChallenge(w, passkeyChallenge{kind: ceremonyConfirm, session: digest(id)})
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":        challenge,
		"rpId":             rpID,
		"timeout":          challengeLifetime.Milliseconds(),
		"userVerification": "required",
		"allowCredentials": allow,
	})
}

// handleReauthPasskey is POST /api/reauth/passkey: like POST /api/reauth,
// with a passkey instead of the password.
func (s *Server) handleReauthPasskey(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	if s.throttled(w, clientAddress(r)) {
		return
	}
	var req passkeyLogin
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	if _, ok := s.takeChallenge(req.Challenge, ceremonyConfirm, digest(id)); !ok {
		writeError(w, http.StatusConflict, "the passkey request has expired; try again")
		return
	}
	if !s.verifyPasskey(w, r, req, "reauth.passkey") {
		return
	}
	until := s.now().Add(reauthWindow)
	if !s.sessions.MarkReauth(id, until) {
		writeError(w, http.StatusUnauthorized, "the session has ended; sign in again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reauth_expires_at": until})
}

// PasskeyInfo is a registered passkey as the settings page lists it.
type PasskeyInfo struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	RPID     string     `json:"rp_id"`
	Created  time.Time  `json:"created"`
	LastUsed *time.Time `json:"last_used"`
}

// handleMFA is GET /api/mfa.
func (s *Server) handleMFA(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	rpID, _, problem := s.passkeySite(r)
	keys := []PasskeyInfo{}
	for _, p := range factors.Passkeys {
		keys = append(keys, PasskeyInfo{ID: p.ID, Name: p.Name, RPID: p.RPID, Created: p.Created, LastUsed: p.LastUsed})
	}
	var since *time.Time
	if factors.TOTP != nil {
		since = &factors.TOTP.Enabled
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"password":        s.password.Exists(),
		"totp":            factors.TOTP != nil,
		"totp_enabled_at": since,
		"passkeys":        keys,
		"rp_id":           rpID,
		"passkey_problem": problem,
	})
}

type passwordOnly struct {
	Password string `json:"password"`
}

// reauthWindow is how long POST /api/reauth lets this session change the
// password and the sign-in factors without the password again.
const reauthWindow = 5 * time.Minute

// accountAuth allows an account change (password, sign-in factors): the
// session confirmed the password recently (POST /api/reauth), or given is
// the right password. Otherwise it answers 403 with reauth_required.
func (s *Server) accountAuth(w http.ResponseWriter, r *http.Request, session auth.Session, given, action string) bool {
	if s.now().Before(session.ReauthUntil) {
		return true
	}
	if given == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "confirm your password first", "reauth_required": true})
		return false
	}
	_, ok := s.checkPassword(w, r, func() (string, error) { return given, nil }, action)
	return ok
}

// reauth reads an optional {password} body and applies accountAuth.
func (s *Server) reauth(w http.ResponseWriter, r *http.Request, session auth.Session, action string) bool {
	var req passwordOnly
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return false
		}
	}
	return s.accountAuth(w, r, session, req.Password, action)
}

// handleReauth is POST /api/reauth {password}: confirms the password for
// the account changes of the next five minutes in this session.
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	var req passwordOnly
	if _, ok := s.checkPassword(w, r, func() (string, error) {
		err := decodeJSON(r, &req)
		return req.Password, err
	}, "reauth"); !ok {
		return
	}
	until := s.now().Add(reauthWindow)
	if !s.sessions.MarkReauth(id, until) {
		writeError(w, http.StatusUnauthorized, "the session has ended; sign in again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reauth_expires_at": until})
}

// handleTOTPSetup is POST /api/mfa/totp/setup {password}: a new secret
// and its otpauth:// link (for the QR code). Nothing changes until
// POST /api/mfa/totp/enable proves the app has it.
func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request, id string, session auth.Session) {
	if !s.reauth(w, r, session, "mfa.totp.setup") {
		return
	}
	if !s.password.Exists() {
		writeError(w, http.StatusConflict, "the authenticator app is a step after the password; set a password first")
		return
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	now := s.now()
	s.mfa.mu.Lock()
	s.mfa.pruneLocked(now)
	s.mfa.setups[digest(id)] = totpSetup{secret: secret, expires: now.Add(totpSetupLifetime)}
	s.mfa.mu.Unlock()
	account := "admin"
	if name, err := os.Hostname(); err == nil && name != "" {
		account = name
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secret": secret,
		"uri":    auth.TOTPURI(secret, "homelab-backup", account),
	})
}

type codeOnly struct {
	Code string `json:"code"`
}

// handleTOTPEnable is POST /api/mfa/totp/enable {code}.
func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	var req codeOnly
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	now := s.now()
	s.mfa.mu.Lock()
	setup, ok := s.mfa.setups[digest(id)]
	s.mfa.mu.Unlock()
	if !ok || !now.Before(setup.expires) {
		writeError(w, http.StatusConflict, "the setup has expired; start again")
		return
	}
	step, ok := auth.VerifyTOTP(setup.secret, req.Code, now, 0)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "wrong code; check the time on the phone and the server")
		return
	}
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	factors.TOTP = &auth.TOTPFactor{Secret: setup.secret, LastStep: step, Enabled: now}
	if !s.saveFactors(w, factors) {
		return
	}
	s.mfa.mu.Lock()
	delete(s.mfa.setups, digest(id))
	s.mfa.mu.Unlock()
	s.sessions.EndOthers(id)
	s.audit.Record(clientAddress(r), "mfa.totp.enable", "")
	writeJSON(w, http.StatusOK, map[string]any{"totp": true})
}

// handleTOTPDisable is POST /api/mfa/totp/disable {password}.
func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request, id string, session auth.Session) {
	if !s.reauth(w, r, session, "mfa.totp.disable") {
		return
	}
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	factors.TOTP = nil
	if !s.saveFactors(w, factors) {
		return
	}
	s.sessions.EndOthers(id)
	s.audit.Record(clientAddress(r), "mfa.totp.disable", "")
	writeJSON(w, http.StatusOK, map[string]any{"totp": false})
}

// handlePasskeyOptions is POST /api/mfa/passkeys/options {password}: the
// options for navigator.credentials.create.
func (s *Server) handlePasskeyOptions(w http.ResponseWriter, r *http.Request, id string, session auth.Session) {
	rpID, _, problem := s.passkeySite(r)
	if problem != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "passkeys cannot be used at this address", "passkey_problem": problem})
		return
	}
	if !s.reauth(w, r, session, "mfa.passkey.add") {
		return
	}
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	if len(factors.Passkeys) >= maxPasskeys {
		writeError(w, http.StatusConflict, fmt.Sprintf("at most %d passkeys; remove one first", maxPasskeys))
		return
	}
	user := factors.UserID
	if user == "" {
		var err error
		if user, err = auth.NewUserID(); err != nil {
			writeErrorFrom(w, http.StatusInternalServerError, "", err)
			return
		}
	}
	challenge, ok := s.newChallenge(w, passkeyChallenge{kind: ceremonyRegister, session: digest(id), user: user})
	if !ok {
		return
	}
	exclude := []map[string]string{}
	for _, p := range factors.Passkeys {
		if p.RPID == rpID {
			exclude = append(exclude, map[string]string{"type": "public-key", "id": p.ID})
		}
	}
	params := []map[string]any{}
	for _, alg := range auth.PasskeyAlgorithms {
		params = append(params, map[string]any{"type": "public-key", "alg": alg})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":          challenge,
		"rp":                 map[string]string{"id": rpID, "name": "homelab-backup"},
		"user":               map[string]string{"id": user, "name": "admin", "displayName": "homelab-backup 管理員"},
		"pubKeyCredParams":   params,
		"timeout":            challengeLifetime.Milliseconds(),
		"attestation":        "none",
		"excludeCredentials": exclude,
		"authenticatorSelection": map[string]string{
			"residentKey":      "required",
			"userVerification": "required",
		},
	})
}

type passkeyRegistration struct {
	Challenge          string `json:"challenge"`
	Name               string `json:"name"`
	ID                 string `json:"id"`
	ClientDataJSON     string `json:"client_data_json"`
	AuthenticatorData  string `json:"authenticator_data"`
	PublicKey          string `json:"public_key"`
	PublicKeyAlgorithm int    `json:"public_key_algorithm"`
}

// handlePasskeyAdd is POST /api/mfa/passkeys.
func (s *Server) handlePasskeyAdd(w http.ResponseWriter, r *http.Request, id string, _ auth.Session) {
	var req passkeyRegistration
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Passkey"
	}
	if utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		writeError(w, http.StatusUnprocessableEntity, "the name must be at most 64 characters without control characters")
		return
	}
	clientData, err1 := b64url(req.ClientDataJSON)
	authData, err2 := b64url(req.AuthenticatorData)
	spki, err3 := b64url(req.PublicKey)
	if err1 != nil || err2 != nil || err3 != nil {
		writeError(w, http.StatusBadRequest, "malformed passkey response")
		return
	}
	issued, ok := s.takeChallenge(req.Challenge, ceremonyRegister, digest(id))
	if !ok {
		writeError(w, http.StatusConflict, "the passkey request has expired; try again")
		return
	}
	rpID, origin, problem := s.passkeySite(r)
	if problem != "" {
		writeError(w, http.StatusConflict, "passkeys cannot be used at this address")
		return
	}
	reg, err := auth.VerifyRegistration(rpID, origin, req.Challenge, clientData, authData, spki, req.PublicKeyAlgorithm)
	if err != nil {
		writeErrorFrom(w, http.StatusUnprocessableEntity, "the passkey was refused: ", err)
		return
	}
	credID := base64.RawURLEncoding.EncodeToString(reg.CredentialID)
	if credID != strings.TrimRight(req.ID, "=") {
		writeError(w, http.StatusUnprocessableEntity, "the passkey was refused: the credential ID does not match")
		return
	}
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	if slices.ContainsFunc(factors.Passkeys, func(p auth.Passkey) bool { return p.ID == credID }) {
		writeError(w, http.StatusConflict, "this passkey is already registered")
		return
	}
	if factors.UserID == "" {
		factors.UserID = issued.user
	}
	factors.Passkeys = append(factors.Passkeys, auth.Passkey{
		ID: credID, Name: name, RPID: rpID,
		PublicKey: base64.StdEncoding.EncodeToString(spki), Algorithm: req.PublicKeyAlgorithm,
		SignCount: reg.SignCount, Created: s.now(),
	})
	if !s.saveFactors(w, factors) {
		return
	}
	s.sessions.EndOthers(id)
	s.audit.Record(clientAddress(r), "mfa.passkey.add", name+" ("+rpID+")")
	writeJSON(w, http.StatusOK, map[string]any{"id": credID, "name": name, "rp_id": rpID})
}

// handlePasskeyRemove is POST /api/mfa/passkeys/{id}/remove {password}.
func (s *Server) handlePasskeyRemove(w http.ResponseWriter, r *http.Request, id string, session auth.Session) {
	if !s.reauth(w, r, session, "mfa.passkey.remove") {
		return
	}
	target := r.PathValue("id")
	s.factorsMu.Lock()
	defer s.factorsMu.Unlock()
	factors, ok := s.loadFactors(w)
	if !ok {
		return
	}
	i := slices.IndexFunc(factors.Passkeys, func(p auth.Passkey) bool { return p.ID == target })
	if i < 0 {
		writeError(w, http.StatusNotFound, "no such passkey")
		return
	}
	if len(factors.Passkeys) == 1 && !s.password.Exists() {
		writeError(w, http.StatusConflict, "this is the last passkey and no password is set; set a password first")
		return
	}
	name := factors.Passkeys[i].Name
	factors.Passkeys = slices.Delete(factors.Passkeys, i, i+1)
	if !s.saveFactors(w, factors) {
		return
	}
	s.sessions.EndOthers(id)
	s.audit.Record(clientAddress(r), "mfa.passkey.remove", name)
	w.WriteHeader(http.StatusNoContent)
}
