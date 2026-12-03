package web

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRclone follows rclone's config state machine for an OAuth backend
// with a password: host, pass, config_is_local, config_token, done.
type fakeRclone struct {
	t       *testing.T
	dir     string
	answers map[string]string
	stopped bool
	auth    *fakeAuth
}

var fakeQuestions = []rcloneOption{
	{Name: "host", Required: true},
	{Name: "pass", IsPassword: true},
	{Name: "config_is_local", Exclusive: true, DefaultStr: "true"},
	{Name: "config_token", Help: "Execute the following on the machine with the web browser:\n\n\trclone authorize \"onedrive\" \"eyJibG9iIjoxfQ\"\n\nThen paste the result.\n"},
}

func (f *fakeRclone) call(path string, in, out any) error {
	var req struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Opt  struct {
			NonInteractive, All, Continue bool
			State, Result                 string
		} `json:"opt"`
		Clear string `json:"clear"`
	}
	data, _ := json.Marshal(in)
	json.Unmarshal(data, &req)
	reply := func(v any) error { d, _ := json.Marshal(v); return json.Unmarshal(d, out) }
	switch path {
	case "core/obscure":
		return reply(map[string]string{"obscured": "OBS-" + req.Clear})
	case "config/create":
		if !req.Opt.NonInteractive || !req.Opt.All || req.Type != "onedrive" {
			f.t.Errorf("create %+v", req)
		}
		return reply(rcloneOut{State: "q0", Option: &fakeQuestions[0]})
	case "config/update":
		if !req.Opt.Continue || !req.Opt.All {
			f.t.Errorf("update %+v", req)
		}
		var i int
		if _, err := fmtSscan(req.Opt.State, &i); err != nil {
			return errors.New("bad state")
		}
		f.answers[fakeQuestions[i].Name] = req.Opt.Result
		if i+1 < len(fakeQuestions) {
			return reply(rcloneOut{State: "q" + string(rune('0'+i+1)), Option: &fakeQuestions[i+1]})
		}
		conf := "[" + req.Name + "]\ntype = onedrive\nhost = " + f.answers["host"] + "\npass = " + f.answers["pass"] + "\ntoken = " + f.answers["config_token"] + "\n"
		os.WriteFile(filepath.Join(f.dir, "rclone.conf"), []byte(conf), 0o600)
		return reply(rcloneOut{})
	}
	return errors.New("unexpected " + path)
}

func fmtSscan(state string, i *int) (int, error) {
	if len(state) != 2 || state[0] != 'q' {
		return 0, errors.New("bad")
	}
	*i = int(state[1] - '0')
	return 1, nil
}

type fakeAuth struct {
	args    []string
	query   string
	stopped bool
}

func (a *fakeAuth) LoginURL() string { return "https://login.example/authorize?state=S1" }
func (a *fakeAuth) State() string    { return "S1" }
func (a *fakeAuth) Stop()            { a.stopped = true }
func (a *fakeAuth) Callback() *url.URL {
	u, _ := url.Parse("http://localhost:53682/")
	return u
}
func (a *fakeAuth) Deliver(u *url.URL) (string, error) {
	a.query = u.RawQuery
	return `{"access_token":"secret-value"}`, nil
}

func wizardFixture(t *testing.T) (*storageFixture, *fakeRclone) {
	s := newStorageFixture(t)
	fake := &fakeRclone{t: t, answers: map[string]string{}}
	s.server.startRcd = func(dir string) (rcCall, func(), error) {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("wizard dir %v %v", info, err)
		}
		fake.dir = dir
		return fake.call, func() { fake.stopped = true }, nil
	}
	s.server.startAuthorize = func(_ string, args []string) (rcloneAuth, error) {
		fake.auth = &fakeAuth{args: args}
		return fake.auth, nil
	}
	return s, fake
}

func TestRcloneWizardOAuthFlow(t *testing.T) {
	s, fake := wizardFixture(t)
	os.WriteFile(s.rclone, []byte("[old]\ntype = local\n"), 0o600)
	do := func(method, path string, body any) (int, WizardStep, string) {
		t.Helper()
		data, _ := json.Marshal(body)
		r := req{method: method, path: path, cookie: s.cookie, headers: map[string]string{csrfHeader: s.csrf}}
		if body != nil {
			r.body = string(data)
		}
		w := s.do(r)
		var st WizardStep
		json.Unmarshal(w.Body.Bytes(), &st)
		var e struct{ Error string }
		json.Unmarshal(w.Body.Bytes(), &e)
		if strings.Contains(w.Body.String(), "secret-value") || strings.Contains(w.Body.String(), "pw123") {
			t.Fatalf("secret in a response: %s", w.Body)
		}
		return w.Code, st, e.Error
	}
	for _, bad := range []wizardStart{{Name: "-x", Backend: "onedrive"}, {Name: "od", Backend: "../x"}} {
		if code, _, _ := do("POST", "/api/rclone/wizard", bad); code != 422 {
			t.Errorf("%+v: %d", bad, code)
		}
	}
	code, st, msg := do("POST", "/api/rclone/wizard", wizardStart{Name: "od", Backend: "onedrive"})
	if code != 200 || st.Question == nil || st.Question.Name != "host" || st.Done {
		t.Fatalf("start: %d %+v %s", code, st, msg)
	}
	if code, _, _ := do("POST", "/api/rclone/wizard/answer", wizardAnswer{State: "q9", Result: "x"}); code != 409 {
		t.Fatalf("stale state: %d", code)
	}
	_, st, _ = do("POST", "/api/rclone/wizard/answer", wizardAnswer{State: st.State, Result: "nas.lan"})
	if st.Question == nil || st.Question.Name != "pass" || !st.Question.Password {
		t.Fatalf("pass: %+v", st)
	}
	// config_is_local is answered by the server: no browser here.
	_, st, _ = do("POST", "/api/rclone/wizard/answer", wizardAnswer{State: st.State, Result: "pw123"})
	if st.Question == nil || st.Question.Name != "config_token" || st.LoginURL == nil || st.CallbackURL == nil ||
		*st.CallbackURL != "http://localhost:53682/" || fake.answers["config_is_local"] != "false" {
		t.Fatalf("token: %+v %v", st, fake.answers)
	}
	if strings.Join(fake.auth.args, " ") != "onedrive eyJibG9iIjoxfQ" {
		t.Errorf("authorize args %v", fake.auth.args)
	}
	for _, bad := range []string{"https://localhost:53682/?state=S1&code=c", "http://evil:53682/?state=S1&code=c",
		"http://localhost:53683/?state=S1&code=c", "http://localhost:53682/x?state=S1&code=c",
		"http://localhost:53682/?state=S2&code=c", "http://localhost:53682/?state=S1&error=access_denied", "not a url"} {
		if code, _, _ := do("POST", "/api/rclone/wizard/callback", wizardCallback{URL: bad}); code != 422 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	code, st, msg = do("POST", "/api/rclone/wizard/callback", wizardCallback{URL: " http://localhost:53682/?state=S1&code=abc "})
	if code != 200 || !st.Done || fake.auth.query != "state=S1&code=abc" || !fake.auth.stopped {
		t.Fatalf("callback: %d %+v %s %+v", code, st, msg, fake.auth)
	}
	if strings.Join(st.Keys, ",") != "host,pass,token,type" {
		t.Errorf("keys %v", st.Keys)
	}
	// Finishing needs the rclone_config version.
	if code, _, _ := do("POST", "/api/rclone/wizard/finish", nil); code != 412 {
		t.Fatalf("finish without If-Match: %d", code)
	}
	version, _, _ := secretVersion(s.rclone)
	got := s.call("POST", "/api/rclone/wizard/finish", version, nil)
	if got.Code != 200 {
		t.Fatalf("finish: %+v", got)
	}
	want := "[old]\ntype = local\n\n[od]\ntype = onedrive\nhost = nas.lan\npass = OBS-pw123\ntoken = {\"access_token\":\"secret-value\"}\n"
	if text := readFile(t, s.rclone); text != want {
		t.Fatalf("got %q", text)
	}
	if !fake.stopped {
		t.Error("rcd still running")
	}
	if _, err := os.Stat(fake.dir); err == nil {
		t.Error("scratch dir left behind")
	}
	if code, _, _ := do("GET", "/api/rclone/wizard", nil); code != 404 {
		t.Errorf("wizard after finish: %d", code)
	}
	if !strings.Contains(s.log.String(), "rclone-wizard.start od (onedrive)") || !strings.Contains(s.log.String(), "rclone-config.write") {
		t.Errorf("audit: %s", s.log)
	}
}

func TestRcloneWizardCancelAndRestart(t *testing.T) {
	s, fake := wizardFixture(t)
	if got := s.call("POST", "/api/rclone/wizard", "", wizardStart{Name: "od", Backend: "onedrive"}); got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	if got := s.call("DELETE", "/api/rclone/wizard", "", nil); got.Code != 204 || !fake.stopped {
		t.Fatalf("cancel: %+v", got)
	}
	// rclone before 1.56 creates the remote without asking anything.
	s.server.startRcd = func(dir string) (rcCall, func(), error) {
		return func(string, any, any) error { return nil }, func() {}, nil
	}
	if got := s.call("POST", "/api/rclone/wizard", "", wizardStart{Name: "od", Backend: "onedrive"}); got.Code != 503 || !strings.Contains(got.Error, "1.56") {
		t.Fatalf("old rclone: %+v", got)
	}
	s.server.startRcd = func(string) (rcCall, func(), error) { return nil, nil, errors.New("no rclone") }
	if got := s.call("POST", "/api/rclone/wizard", "", wizardStart{Name: "od", Backend: "onedrive"}); got.Code != 503 {
		t.Fatalf("no rclone: %+v", got)
	}
}

func TestAuthorizeArgs(t *testing.T) {
	for help, want := range map[string]string{
		"\trclone authorize \"onedrive\"\n":             "onedrive",
		"\trclone authorize \"drive\" \"eyJ4IjoxfQ\"\n": "drive eyJ4IjoxfQ",
		"\trclone authorize \"--evil\"\n":               "box",
		"nothing":                                       "box",
	} {
		if got := strings.Join(authorizeArgs(help, "box"), " "); got != want {
			t.Errorf("%q: %q", help, got)
		}
	}
}

func TestRcloneFatal(t *testing.T) {
	out := "Usage: ...\nUse \"rclone help\".\n2026/12/03 NOTICE: Fatal error: failed to get token: invalid_grant\n"
	if got := rcloneFatal(out); got != "failed to get token: invalid_grant" {
		t.Errorf("%q", got)
	}
	if got := rcloneFatal("a\nb\nc\nd\n"); got != "b / c / d" {
		t.Errorf("%q", got)
	}
}

func TestCallbackFromTheLoginURL(t *testing.T) {
	login, _ := url.Parse("https://login.example/authorize?client_id=x&redirect_uri=http%3A%2F%2Flocalhost%3A53682%2F&state=S")
	cb, err := callbackOf(login)
	if err != nil || cb.String() != "http://localhost:53682/" {
		t.Fatalf("%v %v", cb, err)
	}
	for pasted, want := range map[string]bool{
		"http://localhost:53682/?code=a":  true,
		"http://127.0.0.1:53682?code=a":   true,
		"http://[::1]:53682/?code=a":      true,
		"http://localhost:53683/?code=a":  false,
		"https://localhost:53682/?code=a": false,
		"http://example.com:53682/?c=a":   false,
		"http://localhost:53682/cb?c=a":   false,
	} {
		u, _ := url.Parse(pasted)
		if matchesCallback(u, cb) != want {
			t.Errorf("%s: %v", pasted, !want)
		}
	}
	// A changed redirect (another port and path) is followed.
	login, _ = url.Parse("https://login.example/a?redirect_uri=http%3A%2F%2F127.0.0.1%3A41000%2Foauth&state=S")
	cb, _ = callbackOf(login)
	u, _ := url.Parse("http://localhost:41000/oauth?code=a")
	if !matchesCallback(u, cb) {
		t.Error("changed redirect not matched")
	}
	for _, bad := range []string{"https://l/a?state=S", "https://l/a?redirect_uri=https%3A%2F%2Fevil%2F", "https://l/a?redirect_uri=http%3A%2F%2Fevil%3A1%2F"} {
		login, _ := url.Parse(bad)
		if _, err := callbackOf(login); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestExtractToken(t *testing.T) {
	for out, want := range map[string]string{
		"Paste the following into your remote machine --->\n{\"a\":1}\n<---End paste\n": `{"a":1}`,
		"eyJ0b2tlbiI6MX0\n": "eyJ0b2tlbiI6MX0",
		"":                  "",
	} {
		if got := extractToken(out); got != want {
			t.Errorf("%q: %q", out, got)
		}
	}
	for line, want := range map[string]string{
		`NOTICE: Please go to the following link: http://127.0.0.1:53682/auth?state=Ab_-1`: "http://127.0.0.1:53682/auth?state=Ab_-1",
		// rclone 1.76 logs the bare redirect first; it is not the link.
		`NOTICE: Make sure your Redirect URL is set to "http://localhost:53682/" in your custom config.`: "",
		`go to http://localhost:41000/login?x=1&state=Q9`:                                                "http://localhost:41000/login?x=1&state=Q9",
	} {
		if got := localAuthURL.FindString(line); got != want {
			t.Errorf("%q: %q", line, got)
		}
	}
}
