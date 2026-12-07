package web

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

func (h *harness) send(path, body, cookie, csrf string, host ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := req{method: "POST", path: path, body: body, cookie: cookie}
	if csrf != "" {
		r.headers = map[string]string{csrfHeader: csrf}
	}
	if len(host) > 0 {
		r.host = host[0]
	}
	return h.do(r)
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return out
}

func hasSessionCookie(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == "hb_session" && c.Value != "" {
			return true
		}
	}
	return false
}

// enableTOTP turns the authenticator app on and returns its secret.
func (h *harness) enableTOTP(cookie, csrf string) string {
	h.t.Helper()
	w := h.send("/api/mfa/totp/setup", `{"password":"`+testPassword+`"}`, cookie, csrf)
	if w.Code != 200 {
		h.t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	setup := decode(h.t, w)
	secret := setup["secret"].(string)
	if !strings.HasPrefix(setup["uri"].(string), "otpauth://totp/homelab-backup:") {
		h.t.Errorf("uri %v", setup["uri"])
	}
	code, _ := auth.TOTPCode(secret, h.clock.now)
	if w := h.send("/api/mfa/totp/enable", `{"code":"000000x"}`, cookie, csrf); w.Code != 422 {
		h.t.Errorf("bad code: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/mfa/totp/enable", `{"code":"`+code+`"}`, cookie, csrf); w.Code != 200 {
		h.t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	return secret
}

func TestTOTPSignIn(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	other, _ := h.login()
	if w := h.send("/api/mfa/totp/setup", `{"password":"wrong password!"}`, cookie, csrf); w.Code != 403 {
		t.Fatalf("setup with a wrong password: %d", w.Code)
	}
	secret := h.enableTOTP(cookie, csrf)
	if w := h.do(req{method: "GET", path: "/api/session", cookie: other}); w.Code != 401 {
		t.Errorf("another browser kept its session: %d", w.Code)
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie}); w.Code != 200 {
		t.Errorf("this browser lost its session: %d", w.Code)
	}

	// The password alone no longer signs in.
	w := h.send("/api/login", `{"password":"`+testPassword+`"}`, "", "")
	first := decode(t, w)
	if w.Code != 200 || first["second_factor"] != "totp" || hasSessionCookie(w) {
		t.Fatalf("password step: %d %s", w.Code, w.Body)
	}
	ticket := first["ticket"].(string)

	// The code used to enable it cannot be used again.
	used, _ := auth.TOTPCode(secret, h.clock.now)
	if w := h.send("/api/login/totp", `{"ticket":"`+ticket+`","code":"`+used+`"}`, "", ""); w.Code != 401 {
		t.Errorf("replayed code: %d %s", w.Code, w.Body)
	}
	h.clock.add(30 * time.Second)
	code, _ := auth.TOTPCode(secret, h.clock.now)
	if w := h.send("/api/login/totp", `{"ticket":"wrong","code":"`+code+`"}`, "", ""); w.Code != 401 {
		t.Errorf("unknown ticket: %d", w.Code)
	}
	w = h.send("/api/login/totp", `{"ticket":"`+ticket+`","code":"`+code+`"}`, "", "")
	if w.Code != 200 || !hasSessionCookie(w) {
		t.Fatalf("second step: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/login/totp", `{"ticket":"`+ticket+`","code":"`+code+`"}`, "", ""); w.Code != 401 {
		t.Errorf("ticket reused: %d", w.Code)
	}

	// Five wrong codes end the ticket.
	ticket = decode(t, h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""))["ticket"].(string)
	for range ticketAttempts {
		h.send("/api/login/totp", `{"ticket":"`+ticket+`","code":"000000"}`, "", "")
		live := h.server.mfa.tickets[digest(ticket)]
		if live == nil {
			break
		}
		h.clock.add(16 * time.Minute) // past the throttle; keep the ticket alive
		live.expires = h.clock.now.Add(time.Minute)
	}
	if _, live := h.server.mfa.tickets[digest(ticket)]; live {
		t.Errorf("the ticket survived %d wrong codes", ticketAttempts)
	}
	h.clock.add(time.Hour)

	cookie, csrf = h.loginTOTP(secret)
	if w := h.send("/api/mfa/totp/disable", `{"password":"wrong password!"}`, cookie, csrf); w.Code != 403 {
		t.Errorf("disable with a wrong password: %d", w.Code)
	}
	if w := h.send("/api/mfa/totp/disable", `{"password":"`+testPassword+`"}`, cookie, csrf); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	h.login() // the password alone signs in again
	for _, want := range []string{`"action":"mfa.totp.enable"`, `"action":"login.totp"`, `"action":"login.totp.failed"`, `"action":"mfa.totp.disable"`} {
		data, _ := os.ReadFile(filepath.Join(StateDir, "audit.log"))
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("audit log lacks %s", want)
		}
	}
}

func (h *harness) loginTOTP(secret string) (string, string) {
	h.t.Helper()
	ticket := decode(h.t, h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""))["ticket"].(string)
	h.clock.add(30 * time.Second)
	code, _ := auth.TOTPCode(secret, h.clock.now)
	w := h.send("/api/login/totp", `{"ticket":"`+ticket+`","code":"`+code+`"}`, "", "")
	if w.Code != 200 {
		h.t.Fatalf("totp sign-in: %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "hb_session" {
			return c.Value, decode(h.t, w)["csrf"].(string)
		}
	}
	h.t.Fatal("no cookie")
	return "", ""
}

// testPasskey is an ES256 authenticator.
type testPasskey struct {
	key    *ecdsa.PrivateKey
	credID []byte
	count  uint32
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *testPasskey) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	flags := byte(0x05)
	if attested {
		flags |= 0x40
	}
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, p.count)
	if attested {
		b = append(b, make([]byte, 16)...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(p.credID)))
		b = append(b, p.credID...)
	}
	return b
}

func client(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin})
	return b
}

func (p *testPasskey) assertion(challenge, origin, rpID string) string {
	p.count++
	ad, cd := p.authData(rpID, false), client("webauthn.get", challenge, origin)
	ch := sha256.Sum256(cd)
	d := sha256.Sum256(append(bytes.Clone(ad), ch[:]...))
	sig, _ := ecdsa.SignASN1(rand.Reader, p.key, d[:])
	body, _ := json.Marshal(map[string]string{
		"challenge": challenge, "id": b64(p.credID),
		"client_data_json": b64(cd), "authenticator_data": b64(ad), "signature": b64(sig),
	})
	return string(body)
}

func TestPasskeys(t *testing.T) {
	const host, origin = "localhost:8765", "http://localhost:8765"
	h := defaultHarness(t)
	cookie, csrf := h.login()

	info := decode(t, h.do(req{method: "GET", path: "/api/mfa", cookie: cookie}))
	if info["passkey_problem"] != "ip-address" {
		t.Errorf("127.0.0.1: %v", info)
	}
	if w := h.send("/api/mfa/passkeys/options", `{"password":"`+testPassword+`"}`, cookie, csrf); w.Code != 409 {
		t.Errorf("options on an IP address: %d", w.Code)
	}
	info = decode(t, h.do(req{method: "GET", path: "/api/mfa", cookie: cookie, host: host}))
	if info["passkey_problem"] != "" || info["rp_id"] != "localhost" {
		t.Errorf("localhost: %v", info)
	}

	w := h.send("/api/mfa/passkeys/options", `{"password":"`+testPassword+`"}`, cookie, csrf, host)
	if w.Code != 200 {
		t.Fatalf("options: %d %s", w.Code, w.Body)
	}
	opts := decode(t, w)
	challenge := opts["challenge"].(string)
	if opts["rp"].(map[string]any)["id"] != "localhost" || opts["attestation"] != "none" {
		t.Errorf("options %v", opts)
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pk := &testPasskey{key: key, credID: []byte("cred-1")}
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	register := func(challenge, origin string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"challenge": challenge, "name": "筆電", "id": b64(pk.credID),
			"client_data_json":   b64(client("webauthn.create", challenge, origin)),
			"authenticator_data": b64(pk.authData("localhost", true)),
			"public_key":         b64(spki), "public_key_algorithm": auth.AlgES256,
		})
		return h.send("/api/mfa/passkeys", string(body), cookie, csrf, host)
	}
	if w := register(challenge, "http://evil.example"); w.Code != 422 {
		t.Errorf("wrong origin: %d %s", w.Code, w.Body)
	}
	if w := register(challenge, origin); w.Code != 409 {
		t.Errorf("challenge reused: %d %s", w.Code, w.Body)
	}
	challenge = decode(t, h.send("/api/mfa/passkeys/options", `{"password":"`+testPassword+`"}`, cookie, csrf, host))["challenge"].(string)
	if w := register(challenge, origin); w.Code != 200 {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}

	if m := decode(t, h.do(req{method: "GET", path: "/api/login/methods", host: host})); m["passkey"] != true {
		t.Errorf("methods on localhost: %v", m)
	}
	if m := decode(t, h.do(req{method: "GET", path: "/api/login/methods"})); m["passkey"] != false {
		t.Errorf("methods on 127.0.0.1: %v", m)
	}

	loginChallenge := func() string {
		w := h.send("/api/login/passkey/options", "", "", "", host)
		if w.Code != 200 {
			t.Fatalf("login options: %d %s", w.Code, w.Body)
		}
		return decode(t, w)["challenge"].(string)
	}
	c := loginChallenge()
	w = h.send("/api/login/passkey", pk.assertion(c, origin, "localhost"), "", "", host)
	if w.Code != 200 || !hasSessionCookie(w) {
		t.Fatalf("passkey sign-in: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/login/passkey", pk.assertion(c, origin, "localhost"), "", "", host); w.Code != 401 {
		t.Errorf("challenge replayed: %d", w.Code)
	}
	c = loginChallenge()
	if w := h.send("/api/login/passkey", pk.assertion(c, "http://evil.example", "localhost"), "", "", host); w.Code != 401 {
		t.Errorf("wrong origin: %d", w.Code)
	}

	// A passkey signs in even with the authenticator app on.
	secret := h.enableTOTP(cookie, csrf)
	_ = secret
	c = loginChallenge()
	if w := h.send("/api/login/passkey", pk.assertion(c, origin, "localhost"), "", "", host); w.Code != 200 {
		t.Errorf("passkey with TOTP on: %d %s", w.Code, w.Body)
	}

	if w := h.send("/api/mfa/passkeys/"+b64(pk.credID)+"/remove", `{"password":"wrong password!"}`, cookie, csrf, host); w.Code != 403 {
		t.Errorf("remove with a wrong password: %d", w.Code)
	}
	if w := h.send("/api/mfa/passkeys/"+b64(pk.credID)+"/remove", `{"password":"`+testPassword+`"}`, cookie, csrf, host); w.Code != 204 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if m := decode(t, h.do(req{method: "GET", path: "/api/login/methods", host: host})); m["passkey"] != false {
		t.Errorf("methods after removal: %v", m)
	}
}

func TestTwoFactorCommand(t *testing.T) {
	saved := Dir
	Dir = t.TempDir()
	t.Cleanup(func() { Dir = saved })
	var out bytes.Buffer
	restore := stdio.Swap(&out, &out)
	t.Cleanup(restore)

	if err := TwoFactor("reset"); err != nil || !strings.Contains(out.String(), "nothing to reset") {
		t.Fatalf("empty reset: %v %q", err, out.String())
	}
	file := auth.FactorsFile{Path: FactorsPath()}
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	if err := file.Save(auth.Factors{TOTP: &auth.TOTPFactor{Secret: "ABC", Enabled: now}, Passkeys: []auth.Passkey{{Name: "筆電", RPID: "localhost", Created: now}}}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := TwoFactor("status"); err != nil || !strings.Contains(out.String(), "Authenticator app: on") || !strings.Contains(out.String(), "筆電 (localhost") {
		t.Fatalf("status: %v %q", err, out.String())
	}
	out.Reset()
	if err := TwoFactor("reset"); err != nil || !strings.Contains(out.String(), "the authenticator app and 1 passkey") {
		t.Fatalf("reset: %v %q", err, out.String())
	}
	if _, err := os.Stat(FactorsPath()); !os.IsNotExist(err) {
		t.Error("the factors file is still there")
	}
}

func TestReauthWindow(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	w := h.send("/api/mfa/totp/setup", `{}`, cookie, csrf)
	if w.Code != 403 || decode(t, w)["reauth_required"] != true {
		t.Fatalf("without confirming: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/reauth", `{"password":"wrong password!"}`, cookie, csrf); w.Code != 403 {
		t.Fatalf("wrong password: %d %s", w.Code, w.Body)
	}
	w = h.send("/api/reauth", `{"password":"`+testPassword+`"}`, cookie, csrf)
	if w.Code != 200 || decode(t, w)["reauth_expires_at"] == nil {
		t.Fatalf("reauth: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/mfa/totp/setup", "/api/mfa/passkeys/options"} {
		if w := h.send(path, `{}`, cookie, csrf, "localhost:8765"); w.Code != 200 {
			t.Errorf("%s inside the window: %d %s", path, w.Code, w.Body)
		}
	}
	if w := h.send("/api/password", `{"new":"`+testPassword+`"}`, cookie, csrf); w.Code != 422 {
		t.Errorf("same password: %d %s", w.Code, w.Body)
	}
	other, otherCSRF := h.login()
	if w := h.send("/api/mfa/totp/setup", `{}`, other, otherCSRF); w.Code != 403 || decode(t, w)["reauth_required"] != true {
		t.Errorf("another session shares the window: %d %s", w.Code, w.Body)
	}

	h.clock.add(reauthWindow + time.Second)
	if w := h.send("/api/mfa/totp/disable", `{}`, cookie, csrf); w.Code != 403 || decode(t, w)["reauth_required"] != true {
		t.Errorf("after the window: %d %s", w.Code, w.Body)
	}
	h.send("/api/reauth", `{"password":"`+testPassword+`"}`, cookie, csrf)
	w = h.send("/api/password", `{"new":"a brand new password"}`, cookie, csrf)
	if w.Code != 200 || !hasSessionCookie(w) {
		t.Fatalf("change after confirming: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/login", `{"password":"a brand new password"}`, "", ""); w.Code != 200 {
		t.Errorf("new password: %d", w.Code)
	}
}

// sessionFrom returns the session cookie and CSRF token a response set.
func sessionFrom(t *testing.T, w *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "hb_session" && c.Value != "" {
			return c.Value, decode(t, w)["csrf"].(string)
		}
	}
	t.Fatalf("no session cookie: %d %s", w.Code, w.Body)
	return "", ""
}

func TestPasswordRemoval(t *testing.T) {
	const host, origin = "localhost:8765", "http://localhost:8765"
	h := defaultHarness(t)
	cookie, csrf := h.login()
	h.enableTOTP(cookie, csrf)

	// Without a passkey the password stays.
	if s := decode(t, h.do(req{method: "GET", path: "/api/session", cookie: cookie})); s["reauth_expires_at"] != nil {
		t.Errorf("confirmation window before confirming: %v", s)
	}
	h.send("/api/reauth", `{"password":"`+testPassword+`"}`, cookie, csrf)
	if w := h.send("/api/password/remove", `{}`, cookie, csrf, host); w.Code != 409 {
		t.Fatalf("remove without a passkey: %d %s", w.Code, w.Body)
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	register := func(cookie, csrf string, pk *testPasskey) {
		t.Helper()
		w := h.send("/api/mfa/passkeys/options", `{}`, cookie, csrf, host)
		if w.Code != 200 {
			t.Fatalf("options: %d %s", w.Code, w.Body)
		}
		challenge := decode(t, w)["challenge"].(string)
		der, _ := x509.MarshalPKIXPublicKey(&pk.key.PublicKey)
		body, _ := json.Marshal(map[string]any{
			"challenge": challenge, "name": "key", "id": b64(pk.credID),
			"client_data_json":   b64(client("webauthn.create", challenge, origin)),
			"authenticator_data": b64(pk.authData("localhost", true)),
			"public_key":         b64(der), "public_key_algorithm": auth.AlgES256,
		})
		if w := h.send("/api/mfa/passkeys", string(body), cookie, csrf, host); w.Code != 200 {
			t.Fatalf("register: %d %s", w.Code, w.Body)
		}
	}
	pk := &testPasskey{key: key, credID: []byte("cred-a")}
	register(cookie, csrf, pk)
	// A passkey for another host name does not do.
	if w := h.send("/api/password/remove", `{}`, cookie, csrf); w.Code != 409 {
		t.Errorf("remove on 127.0.0.1: %d %s", w.Code, w.Body)
	}

	w := h.send("/api/password/remove", `{}`, cookie, csrf, host)
	if w.Code != 200 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	cookie, csrf = sessionFrom(t, w)
	if h.password.Exists() {
		t.Fatal("the password file is still there")
	}
	info := decode(t, h.do(req{method: "GET", path: "/api/mfa", cookie: cookie, host: host}))
	if info["password"] != false || info["totp"] != false {
		t.Errorf("after removal: %v", info)
	}
	if m := decode(t, h.do(req{method: "GET", path: "/api/login/methods", host: host})); m["password"] != false || m["passkey"] != true {
		t.Errorf("methods: %v", m)
	}
	if w := h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""); w.Code != 503 || decode(t, w)["no_password"] != true {
		t.Errorf("password sign-in without a password: %d %s", w.Code, w.Body)
	}

	// The new session works; a passkey signs in.
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie, host: host}); w.Code != 200 {
		t.Fatalf("session after removal: %d", w.Code)
	}
	c := decode(t, h.send("/api/login/passkey/options", "", "", "", host))["challenge"].(string)
	w = h.send("/api/login/passkey", pk.assertion(c, origin, "localhost"), "", "", host)
	if w.Code != 200 {
		t.Fatalf("passkey sign-in without a password: %d %s", w.Code, w.Body)
	}
	cookie, csrf = sessionFrom(t, w)

	// Confirmations use a passkey now.
	if w := h.send("/api/reauth", `{"password":"x"}`, cookie, csrf, host); w.Code != 409 {
		t.Errorf("password confirmation: %d", w.Code)
	}
	if w := h.send("/api/mfa/totp/setup", `{}`, cookie, csrf, host); w.Code != 403 {
		t.Errorf("setup before confirming: %d", w.Code)
	}
	confirm := func(cookie, csrf string, origin string) *httptest.ResponseRecorder {
		t.Helper()
		w := h.send("/api/reauth/passkey/options", "", cookie, csrf, host)
		if w.Code != 200 {
			t.Fatalf("confirm options: %d %s", w.Code, w.Body)
		}
		c := decode(t, w)["challenge"].(string)
		return h.send("/api/reauth/passkey", pk.assertion(c, origin, "localhost"), cookie, csrf, host)
	}
	if w := confirm(cookie, csrf, "http://evil.example"); w.Code != 403 {
		t.Errorf("confirm with a wrong origin: %d", w.Code)
	}
	// A sign-in challenge does not confirm.
	c = decode(t, h.send("/api/login/passkey/options", "", "", "", host))["challenge"].(string)
	if w := h.send("/api/reauth/passkey", pk.assertion(c, origin, "localhost"), cookie, csrf, host); w.Code != 409 {
		t.Errorf("sign-in challenge used to confirm: %d", w.Code)
	}
	if w := confirm(cookie, csrf, origin); w.Code != 200 || decode(t, w)["reauth_expires_at"] == nil {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	if s := decode(t, h.do(req{method: "GET", path: "/api/session", cookie: cookie, host: host})); s["reauth_expires_at"] == nil {
		t.Errorf("session without the confirmation window: %v", s)
	}
	if w := h.send("/api/mfa/totp/setup", `{}`, cookie, csrf, host); w.Code != 409 {
		t.Errorf("TOTP without a password: %d %s", w.Code, w.Body)
	}
	if w := h.send("/api/mfa/passkeys/"+b64(pk.credID)+"/remove", `{}`, cookie, csrf, host); w.Code != 409 {
		t.Errorf("removing the last passkey: %d %s", w.Code, w.Body)
	}

	// Setting a password again ends the passkey-only sessions.
	w = h.send("/api/password", `{"new":"a brand new password"}`, cookie, csrf, host)
	if w.Code != 200 {
		t.Fatalf("set a password: %d %s", w.Code, w.Body)
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie, host: host}); w.Code != 401 {
		t.Errorf("old session after setting a password: %d", w.Code)
	}
	if w := h.send("/api/login", `{"password":"a brand new password"}`, "", ""); w.Code != 200 {
		t.Errorf("sign in with the new password: %d %s", w.Code, w.Body)
	}
}

type notifyReader struct {
	r    io.Reader
	once sync.Once
	read chan struct{}
}

func (n *notifyReader) Read(p []byte) (int, error) {
	n.once.Do(func() { close(n.read) })
	return n.r.Read(p)
}

func TestTOTPConcurrentRequestsRecheckTicketAndThrottle(t *testing.T) {
	queueTOTP := func(h *harness, ticket, code string) (*httptest.ResponseRecorder, <-chan struct{}) {
		body := &notifyReader{
			r:    strings.NewReader(`{"ticket":"` + ticket + `","code":"` + code + `"}`),
			read: make(chan struct{}),
		}
		hr := httptest.NewRequest("POST", "/api/login/totp", body)
		hr.Host = "127.0.0.1:8765"
		hr.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.handler.ServeHTTP(rec, hr)
		}()
		<-body.read
		// Give the request goroutine a moment to reach factorsMu.Lock().
		time.Sleep(15 * time.Millisecond)
		return rec, done
	}

	t.Run("ticket exhausted while queued on factorsMu", func(t *testing.T) {
		h := defaultHarness(t)
		h.server.throttle.PerClient = 100
		h.server.throttle.GlobalFailures = 100
		cookie, csrf := h.login()
		secret := h.enableTOTP(cookie, csrf)
		h.clock.add(30 * time.Second)
		code, err := auth.TOTPCode(secret, h.clock.now)
		if err != nil {
			t.Fatal(err)
		}
		ticket := decode(t, h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""))["ticket"].(string)

		h.server.factorsMu.Lock()
		rec, done := queueTOTP(h, ticket, code)
		h.server.mfa.mu.Lock()
		h.server.mfa.tickets[digest(ticket)].attempts = ticketAttempts
		delete(h.server.mfa.tickets, digest(ticket))
		h.server.mfa.mu.Unlock()
		h.server.factorsMu.Unlock()
		<-done

		if rec.Code != http.StatusUnauthorized || hasSessionCookie(rec) {
			t.Fatalf("queued request got %d %s (cookie=%v), want 401 without session", rec.Code, rec.Body, hasSessionCookie(rec))
		}
	})

	t.Run("ticket attempts exhausted in place while queued on factorsMu", func(t *testing.T) {
		h := defaultHarness(t)
		h.server.throttle.PerClient = 100
		h.server.throttle.GlobalFailures = 100
		cookie, csrf := h.login()
		secret := h.enableTOTP(cookie, csrf)
		h.clock.add(30 * time.Second)
		code, err := auth.TOTPCode(secret, h.clock.now)
		if err != nil {
			t.Fatal(err)
		}
		ticket := decode(t, h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""))["ticket"].(string)

		h.server.factorsMu.Lock()
		rec, done := queueTOTP(h, ticket, code)
		h.server.mfa.mu.Lock()
		h.server.mfa.tickets[digest(ticket)].attempts = ticketAttempts
		h.server.mfa.mu.Unlock()
		h.server.factorsMu.Unlock()
		<-done

		if rec.Code != http.StatusUnauthorized || hasSessionCookie(rec) {
			t.Fatalf("queued request got %d %s (cookie=%v), want 401 without session", rec.Code, rec.Body, hasSessionCookie(rec))
		}
	})

	t.Run("throttle lockout while queued on factorsMu", func(t *testing.T) {
		h := defaultHarness(t)
		cookie, csrf := h.login()
		secret := h.enableTOTP(cookie, csrf)
		h.clock.add(30 * time.Second)
		code, err := auth.TOTPCode(secret, h.clock.now)
		if err != nil {
			t.Fatal(err)
		}
		ticket := decode(t, h.send("/api/login", `{"password":"`+testPassword+`"}`, "", ""))["ticket"].(string)

		h.server.factorsMu.Lock()
		rec, done := queueTOTP(h, ticket, code)
		for range 5 {
			h.server.throttle.Failure("192.0.2.1")
		}
		h.server.factorsMu.Unlock()
		<-done

		if rec.Code != http.StatusTooManyRequests || hasSessionCookie(rec) {
			t.Fatalf("queued request got %d %s (cookie=%v), want 429 without session", rec.Code, rec.Body, hasSessionCookie(rec))
		}
	})
}

func TestPasswordRemovalDoesNotReviveOldPasskeySession(t *testing.T) {
	const host, origin = "localhost:8765", "http://localhost:8765"
	registerAndSwitchToPasskeyOnly := func(t *testing.T) (*harness, *testPasskey, string, string) {
		t.Helper()
		h := defaultHarness(t)
		cookie, csrf := h.login()
		h.send("/api/reauth", `{"password":"`+testPassword+`"}`, cookie, csrf, host)

		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		pk := &testPasskey{key: key, credID: []byte("cred-revive")}
		der, err := x509.MarshalPKIXPublicKey(&pk.key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		w := h.send("/api/mfa/passkeys/options", `{}`, cookie, csrf, host)
		if w.Code != http.StatusOK {
			t.Fatalf("options: %d %s", w.Code, w.Body)
		}
		challenge := decode(t, w)["challenge"].(string)
		body, _ := json.Marshal(map[string]any{
			"challenge": challenge, "name": "key", "id": b64(pk.credID),
			"client_data_json":   b64(client("webauthn.create", challenge, origin)),
			"authenticator_data": b64(pk.authData("localhost", true)),
			"public_key":         b64(der), "public_key_algorithm": auth.AlgES256,
		})
		if w := h.send("/api/mfa/passkeys", string(body), cookie, csrf, host); w.Code != http.StatusOK {
			t.Fatalf("register: %d %s", w.Code, w.Body)
		}
		w = h.send("/api/password/remove", `{}`, cookie, csrf, host)
		if w.Code != http.StatusOK {
			t.Fatalf("remove: %d %s", w.Code, w.Body)
		}
		cookie, csrf = sessionFrom(t, w)
		return h, pk, cookie, csrf
	}

	confirmPasskey := func(t *testing.T, h *harness, pk *testPasskey, cookie, csrf string) {
		t.Helper()
		w := h.send("/api/reauth/passkey/options", "", cookie, csrf, host)
		if w.Code != http.StatusOK {
			t.Fatalf("reauth options: %d %s", w.Code, w.Body)
		}
		c := decode(t, w)["challenge"].(string)
		w = h.send("/api/reauth/passkey", pk.assertion(c, origin, "localhost"), cookie, csrf, host)
		if w.Code != http.StatusOK {
			t.Fatalf("reauth passkey: %d %s", w.Code, w.Body)
		}
	}

	t.Run("web password set then remove", func(t *testing.T) {
		h, pk, oldCookie, _ := registerAndSwitchToPasskeyOnly(t)

		// Sign in on a second browser while passkeys-only, set a password, then remove it.
		c := decode(t, h.send("/api/login/passkey/options", "", "", "", host))["challenge"].(string)
		w := h.send("/api/login/passkey", pk.assertion(c, origin, "localhost"), "", "", host)
		if w.Code != http.StatusOK {
			t.Fatalf("second login: %d %s", w.Code, w.Body)
		}
		adminCookie, adminCSRF := sessionFrom(t, w)
		confirmPasskey(t, h, pk, adminCookie, adminCSRF)

		w = h.send("/api/password", `{"new":"temporary password 1"}`, adminCookie, adminCSRF, host)
		if w.Code != http.StatusOK {
			t.Fatalf("set password: %d %s", w.Code, w.Body)
		}
		adminCookie, adminCSRF = sessionFrom(t, w)
		w = h.send("/api/reauth", `{"password":"temporary password 1"}`, adminCookie, adminCSRF, host)
		if w.Code != http.StatusOK {
			t.Fatalf("reauth password: %d %s", w.Code, w.Body)
		}
		w = h.send("/api/password/remove", `{}`, adminCookie, adminCSRF, host)
		if w.Code != http.StatusOK {
			t.Fatalf("remove password again: %d %s", w.Code, w.Body)
		}

		// oldCookie was never used while the password existed and is still within idle timeout.
		if w := h.do(req{method: "GET", path: "/api/session", cookie: oldCookie, host: host}); w.Code != http.StatusUnauthorized {
			t.Fatalf("old passkey-only session revived: %d %s", w.Code, w.Body)
		}
	})

	t.Run("cli password set then web remove", func(t *testing.T) {
		h, _, oldCookie, _ := registerAndSwitchToPasskeyOnly(t)
		if err := h.password.Write("cli set password 1"); err != nil {
			t.Fatal(err)
		}
		w := h.send("/api/login", `{"password":"cli set password 1"}`, "", "", host)
		if w.Code != http.StatusOK {
			t.Fatalf("login after cli passwd: %d %s", w.Code, w.Body)
		}
		adminCookie, adminCSRF := sessionFrom(t, w)
		w = h.send("/api/reauth", `{"password":"cli set password 1"}`, adminCookie, adminCSRF, host)
		if w.Code != http.StatusOK {
			t.Fatalf("reauth: %d %s", w.Code, w.Body)
		}
		w = h.send("/api/password/remove", `{}`, adminCookie, adminCSRF, host)
		if w.Code != http.StatusOK {
			t.Fatalf("remove password: %d %s", w.Code, w.Body)
		}

		if w := h.do(req{method: "GET", path: "/api/session", cookie: oldCookie, host: host}); w.Code != http.StatusUnauthorized {
			t.Fatalf("old passkey-only session revived after cli passwd: %d %s", w.Code, w.Body)
		}
	})
}
