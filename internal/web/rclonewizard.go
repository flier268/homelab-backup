package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// The rclone wizard creates a remote with rclone's own questions
// ("rclone config create --non-interactive --all"), asked through a
// private "rclone rcd" on a unix socket so that answers (passwords
// included) never appear on a command line. OAuth backends are finished
// without a browser on this host: the server runs "rclone authorize",
// hands the provider's login URL to the browser, and the user pastes back
// the http://localhost:53682/?code=... address the login ends on, which
// the server delivers to rclone. rclone writes to a scratch config; the
// finished remote is merged into rclone_config with the usual write path
// (If-Match, global lock, .bak, atomic write).

// wizardIdle ends an unused wizard (and its rclone processes).
const wizardIdle = 15 * time.Minute

// rcCall posts in as JSON to an rclone rc path and decodes the answer.
type rcCall func(path string, in, out any) error

// rcloneAuth is one running "rclone authorize".
type rcloneAuth interface {
	// LoginURL is the provider's login page; State is its OAuth state and
	// Callback its redirect_uri.
	LoginURL() string
	State() string
	Callback() *url.URL
	// Deliver passes the pasted redirect to rclone and returns what
	// "rclone authorize" prints for config_token.
	Deliver(pasted *url.URL) (string, error)
	Stop()
}

// rcloneOption is a question as rclone's config state machine sends it.
type rcloneOption struct {
	Name       string `json:"Name"`
	Help       string `json:"Help"`
	DefaultStr string `json:"DefaultStr"`
	Examples   []struct {
		Value string `json:"Value"`
		Help  string `json:"Help"`
	} `json:"Examples"`
	Exclusive  bool   `json:"Exclusive"`
	Required   bool   `json:"Required"`
	IsPassword bool   `json:"IsPassword"`
	Sensitive  bool   `json:"Sensitive"`
	Advanced   bool   `json:"Advanced"`
	Type       string `json:"Type"`
}

type rcloneOut struct {
	State  string        `json:"State"`
	Option *rcloneOption `json:"Option"`
	Error  string        `json:"Error"`
}

// WizardQuestion is a question for the browser.
type WizardQuestion struct {
	Name      string          `json:"name"`
	Help      string          `json:"help"`
	Default   string          `json:"default"`
	Examples  []WizardExample `json:"examples"`
	Exclusive bool            `json:"exclusive"`
	Required  bool            `json:"required"`
	Password  bool            `json:"password"`
	// Sensitive values (host names, user names) are kept out of logs.
	Sensitive bool   `json:"sensitive"`
	Advanced  bool   `json:"advanced"`
	Type      string `json:"type"`
}

type WizardExample struct {
	Value string `json:"value"`
	Help  string `json:"help"`
}

// WizardStep is the wizard's state for the browser.
type WizardStep struct {
	Name     string          `json:"name"`
	Backend  string          `json:"backend"`
	State    string          `json:"state"`
	Question *WizardQuestion `json:"question"`
	Error    string          `json:"error"`
	// LoginURL is set while rclone waits for an OAuth login.
	LoginURL *string `json:"login_url"`
	// CallbackURL is where that login returns to (its redirect_uri); the
	// user pastes the address that starts with it.
	CallbackURL *string `json:"callback_url"`
	Done        bool    `json:"done"`
	// Keys of the finished remote (values are never sent).
	Keys []string `json:"keys"`
}

type rcloneWizard struct {
	dir       string
	rc        rcCall
	stop      func()
	name      string
	backend   string
	last      rcloneOut
	passwords map[string]string // option name → the clear value given
	auth      rcloneAuth
	timer     *time.Timer
}

func (z *rcloneWizard) end() {
	if z.timer != nil {
		z.timer.Stop()
	}
	if z.auth != nil {
		z.auth.Stop()
	}
	z.stop()
	_ = os.RemoveAll(z.dir)
}

func (z *rcloneWizard) step() WizardStep {
	st := WizardStep{Name: z.name, Backend: z.backend, State: z.last.State, Error: z.last.Error, Keys: []string{}}
	if z.auth != nil {
		st.LoginURL = ptr(z.auth.LoginURL())
		st.CallbackURL = ptr(z.auth.Callback().String())
	}
	if o := z.last.Option; o != nil {
		q := &WizardQuestion{Name: o.Name, Help: o.Help, Default: o.DefaultStr, Exclusive: o.Exclusive, Required: o.Required,
			Password: o.IsPassword, Sensitive: o.Sensitive, Advanced: o.Advanced, Type: o.Type, Examples: []WizardExample{}}
		if q.Password {
			q.Default = ""
		}
		for _, e := range o.Examples {
			q.Examples = append(q.Examples, WizardExample{Value: e.Value, Help: e.Help})
		}
		st.Question = q
	}
	if z.last.State == "" && z.last.Option == nil {
		st.Done = true
		if sec, err := z.section(); err == nil {
			for _, l := range sec.lines {
				if k, _, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
					st.Keys = append(st.Keys, strings.TrimSpace(k))
				}
			}
			sort.Strings(st.Keys)
		}
	}
	return st
}

// section is the finished remote in the scratch config, with the
// passwords rclone left in the clear obscured (rclone 1.76 does not
// obscure answers given with --continue; a later one may).
func (z *rcloneWizard) section() (rcloneSection, error) {
	data, err := os.ReadFile(filepath.Join(z.dir, "rclone.conf"))
	if err != nil {
		return rcloneSection{}, errs.FromOS(err)
	}
	sections, err := parseRcloneConf(string(normalizeNewlines(data)))
	if err != nil {
		return rcloneSection{}, err
	}
	for _, sec := range sections {
		if sec.name != z.name {
			continue
		}
		for i, l := range sec.lines {
			k, v, ok := strings.Cut(l, "=")
			clear, asked := z.passwords[strings.TrimSpace(k)]
			if !ok || !asked || clear == "" || strings.TrimSpace(v) != clear {
				continue
			}
			var out struct {
				Obscured string `json:"obscured"`
			}
			if err := z.rc("core/obscure", map[string]string{"clear": clear}, &out); err != nil || out.Obscured == "" {
				return rcloneSection{}, errs.Failedf("cannot obscure %s: %v", strings.TrimSpace(k), err)
			}
			sec.lines[i] = strings.TrimSpace(k) + " = " + out.Obscured
		}
		return sec, nil
	}
	return rcloneSection{}, errs.Failedf("rclone did not write the remote %s", z.name)
}

// advance records rclone's answer, answering the questions this server
// always answers itself, and starts "rclone authorize" when rclone asks
// for a token.
func (s *Server) advance(z *rcloneWizard, out rcloneOut) error {
	for out.Option != nil && out.Option.Name == "config_is_local" && out.Error == "" {
		// There is no browser on this host (or in its container).
		next, err := s.rcloneContinue(z, out.State, "false")
		if err != nil {
			return err
		}
		out = next
	}
	z.last = out
	if out.Option != nil && out.Option.Name == "config_token" && z.auth == nil {
		args := authorizeArgs(out.Option.Help, z.backend)
		auth, err := s.startAuthorize(z.dir, args)
		if err != nil {
			return errs.Failedf("rclone authorize: %v", err)
		}
		z.auth = auth
	}
	return nil
}

func (s *Server) rcloneContinue(z *rcloneWizard, state, result string) (rcloneOut, error) {
	var out rcloneOut
	err := z.rc("config/update", map[string]any{
		"name": z.name, "parameters": map[string]string{},
		"opt": map[string]any{"nonInteractive": true, "all": true, "continue": true, "state": state, "result": result},
	}, &out)
	return out, err
}

var authorizeHelp = regexp.MustCompile(`rclone authorize "([^"\s]+)"(?: "([^"\s]+)")?`)

// authorizeArgs are the arguments rclone's question tells the user to
// run "rclone authorize" with (a backend may add a config blob).
func authorizeArgs(help, backend string) []string {
	if m := authorizeHelp.FindStringSubmatch(help); m != nil && !strings.HasPrefix(m[1], "-") {
		if m[2] != "" && !strings.HasPrefix(m[2], "-") {
			return []string{m[1], m[2]}
		}
		return []string{m[1]}
	}
	return []string{backend}
}

// wizard returns the running wizard, touching its idle timer.
func (s *Server) wizard(w http.ResponseWriter) *rcloneWizard {
	z := s.wiz
	if z == nil {
		writeError(w, http.StatusNotFound, "no rclone wizard is running; start one")
		return nil
	}
	z.timer.Reset(wizardIdle)
	return z
}

func (s *Server) endWizard() {
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	if s.wiz != nil {
		s.wiz.end()
		s.wiz = nil
	}
}

type wizardStart struct {
	Name    string `json:"name"`
	Backend string `json:"backend"`
}

// handleWizardStart is POST /api/rclone/wizard: starts (or restarts) the
// wizard for a new remote.
func (s *Server) handleWizardStart(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req wizardStart
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"name": "...", "backend": "..."}`)
		return
	}
	if !rcloneName.MatchString(req.Name) {
		writeError(w, http.StatusUnprocessableEntity, "the remote name may use letters, digits, _ . + @ - and inner spaces")
		return
	}
	if !regexp.MustCompile(`^[a-z0-9]+$`).MatchString(req.Backend) {
		writeError(w, http.StatusUnprocessableEntity, "unknown backend")
		return
	}
	if _, _, ok := s.secretTarget(w, "rclone_config"); !ok {
		return
	}
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	if s.wiz != nil {
		s.wiz.end()
		s.wiz = nil
	}
	dir := filepath.Join(StateDir, "rclone-wizard")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = os.Chmod(dir, 0o700)
	rc, stop, err := s.startRcd(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		writeError(w, http.StatusServiceUnavailable, "cannot start rclone ("+err.Error()+"); paste the remote's configuration instead")
		return
	}
	z := &rcloneWizard{dir: dir, rc: rc, stop: stop, name: req.Name, backend: req.Backend, passwords: map[string]string{}}
	var out rcloneOut
	err = rc("config/create", map[string]any{
		"name": req.Name, "type": req.Backend, "parameters": map[string]string{},
		"opt": map[string]any{"nonInteractive": true, "all": true},
	}, &out)
	if err == nil {
		err = s.advance(z, out)
	}
	if err != nil {
		z.end()
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if out.State == "" && out.Option == nil && out.Error == "" {
		// rclone before 1.56 ignores the non-interactive questions and
		// creates the remote at once, without asking anything.
		z.end()
		writeError(w, http.StatusServiceUnavailable, "this rclone does not ask configuration questions (it needs rclone 1.56 or later); update rclone or paste the remote's configuration instead")
		return
	}
	z.timer = time.AfterFunc(wizardIdle, s.endWizard)
	s.wiz = z
	s.audit.Record(clientAddress(r), "rclone-wizard.start", req.Name+" ("+req.Backend+")")
	writeJSON(w, http.StatusOK, z.step())
}

func (s *Server) handleWizardGet(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	if z := s.wizard(w); z != nil {
		writeJSON(w, http.StatusOK, z.step())
	}
}

type wizardAnswer struct {
	State  string `json:"state"`
	Result string `json:"result"`
}

// handleWizardAnswer is POST /api/rclone/wizard/answer.
func (s *Server) handleWizardAnswer(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req wizardAnswer
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"state": "...", "result": "..."}`)
		return
	}
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	z := s.wizard(w)
	if z == nil {
		return
	}
	if req.State != z.last.State || z.last.Option == nil {
		writeError(w, http.StatusConflict, "the wizard has moved on (another browser tab?); reload it")
		return
	}
	if strings.ContainsAny(req.Result, "\r\n\x00") && z.last.Option.Name != "config_token" {
		writeError(w, http.StatusUnprocessableEntity, "the answer must be one line")
		return
	}
	if o := z.last.Option; o.IsPassword {
		z.passwords[o.Name] = req.Result
	}
	out, err := s.rcloneContinue(z, req.State, req.Result)
	if err == nil {
		err = s.advance(z, out)
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, z.step())
}

type wizardCallback struct {
	URL string `json:"url"`
}

// handleWizardCallback is POST /api/rclone/wizard/callback: the address
// the provider's login redirected the browser to.
func (s *Server) handleWizardCallback(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req wizardCallback
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"url": "http://localhost:53682/?..."}`)
		return
	}
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	z := s.wizard(w)
	if z == nil {
		return
	}
	if z.auth == nil || z.last.Option == nil || z.last.Option.Name != "config_token" {
		writeError(w, http.StatusConflict, "rclone is not waiting for a login")
		return
	}
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || !matchesCallback(u, z.auth.Callback()) {
		writeError(w, http.StatusUnprocessableEntity, "paste the whole address the login ended on: "+z.auth.Callback().String()+"?code=…")
		return
	}
	q := u.Query()
	if q.Get("state") != z.auth.State() {
		writeError(w, http.StatusUnprocessableEntity, "this address belongs to another login; open the login link again")
		return
	}
	if q.Get("code") == "" {
		msg := q.Get("error_description")
		if msg == "" {
			msg = q.Get("error")
		}
		writeError(w, http.StatusUnprocessableEntity, "the login did not succeed: "+msg)
		return
	}
	token, err := z.auth.Deliver(u)
	z.auth.Stop()
	z.auth = nil
	if err != nil {
		// rclone asks for the token again; a new login link is made.
		_ = s.advance(z, z.last)
		writeError(w, http.StatusBadGateway, "rclone could not get a token: "+err.Error())
		return
	}
	out, err := s.rcloneContinue(z, z.last.State, token)
	if err == nil {
		err = s.advance(z, out)
	}
	if err != nil {
		// Still at the token question: offer a new login link.
		_ = s.advance(z, z.last)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, z.step())
}

// handleWizardFinish is POST /api/rclone/wizard/finish: merges the new
// remote into rclone_config (If-Match: its version) and ends the wizard.
func (s *Server) handleWizardFinish(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	s.wizMu.Lock()
	defer s.wizMu.Unlock()
	z := s.wizard(w)
	if z == nil {
		return
	}
	if !z.step().Done {
		writeError(w, http.StatusConflict, "rclone still has questions")
		return
	}
	sec, err := z.section()
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	_, path, ok := s.secretTarget(w, "rclone_config")
	if !ok {
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	s.writeSecret(rec, r, path, false, "rclone-config.write", func(current string) ([]byte, error) {
		existing, err := parseRcloneConf(current)
		if err != nil {
			return nil, errs.Invalidf("the current %s: %v", path, err)
		}
		return mergeRclone(existing, []rcloneSection{sec}, nil), nil
	})
	if rec.status == http.StatusOK {
		z.end()
		s.wiz = nil
	}
}

// handleWizardCancel is DELETE /api/rclone/wizard.
func (s *Server) handleWizardCancel(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	s.endWizard()
	w.WriteHeader(http.StatusNoContent)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// RcloneProvider is one backend rclone can configure.
type RcloneProvider struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// handleRcloneProviders is GET /api/rclone/providers.
func (s *Server) handleRcloneProviders(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	res, err := s.run([]string{"rclone", "config", "providers"}, runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 30 * time.Second})
	if err != nil || res.ReturnCode != 0 {
		writeError(w, http.StatusServiceUnavailable, "rclone is not installed or does not work")
		return
	}
	var all []struct {
		Name        string `json:"Name"`
		Description string `json:"Description"`
		Hide        bool   `json:"Hide"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &all); err != nil {
		writeError(w, http.StatusBadGateway, "unexpected rclone config providers output")
		return
	}
	out := []RcloneProvider{}
	for _, p := range all {
		if !p.Hide {
			out = append(out, RcloneProvider{Name: p.Name, Description: p.Description})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}
