package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// rcloneEnv is the environment of the wizard's rclone processes: the
// scratch config and cache in dir, never the real rclone_config.
func rcloneEnv(dir, config string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RCLONE_") {
			env = append(env, kv)
		}
	}
	return append(env, "RCLONE_CONFIG="+filepath.Join(dir, config), "RCLONE_CACHE_DIR="+filepath.Join(dir, "cache"))
}

func startGroup(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Start()
}

// stopGroup ends cmd's process group and waits for it.
func stopGroup(cmd *exec.Cmd, done <-chan struct{}) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

// startRcd runs "rclone rcd" without a command-line secret: on
// dir/rc.sock (dir is 0700, so only root can connect, rclone 1.61 and
// later) or, for older rclone, on a free 127.0.0.1 port with a random
// user and password passed in the environment (which other users cannot
// read, unlike the command line).
func startRcd(dir string) (rcCall, func(), error) {
	sock := filepath.Join(dir, "rc.sock")
	stop, err := runRcd(dir, []string{"--rc-addr", "unix://" + sock, "--rc-no-auth"}, nil, func() bool {
		info, err := os.Lstat(sock)
		return err == nil && info.Mode()&os.ModeSocket != 0
	})
	if err == nil {
		return rcClient(&http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}, "http://rclone/", "", ""), stop, nil
	}
	l, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		return nil, nil, err
	}
	addr := l.Addr().String()
	l.Close()
	user, pass := randomHex(12), randomHex(24)
	stop, err2 := runRcd(dir, []string{"--rc-addr", addr}, []string{"RCLONE_RC_USER=" + user, "RCLONE_RC_PASS=" + pass}, func() bool {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if err2 != nil {
		return nil, nil, errs.Failedf("%v; %v", err, err2)
	}
	return rcClient(&http.Transport{}, "http://"+addr+"/", user, pass), stop, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runRcd starts "rclone rcd ARGS" and waits until ready() or it exits.
func runRcd(dir string, args, env []string, ready func() bool) (func(), error) {
	cmd := exec.Command("rclone", append([]string{"rcd"}, args...)...)
	cmd.Env = append(rcloneEnv(dir, "rclone.conf"), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &lockedWriter{&sync.Mutex{}, &stderr}
	if err := startGroup(cmd); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	stop := func() { stopGroup(cmd, done) }
	for deadline := time.Now().Add(10 * time.Second); !ready(); {
		select {
		case <-done:
			return nil, errs.Failedf("rclone rcd exited: %s", rcloneFatal(stderr.String()))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			stop()
			return nil, errs.Failedf("rclone rcd did not start")
		}
	}
	return stop, nil
}

// rcClient posts JSON to the rc API at base.
func rcClient(transport *http.Transport, base, user, pass string) rcCall {
	client := &http.Client{Timeout: 2 * time.Minute, Transport: transport}
	return func(path string, in, out any) error {
		body, _ := json.Marshal(in)
		req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		if res.StatusCode != http.StatusOK {
			var e struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(data, &e) == nil && e.Error != "" {
				return errs.Failedf("rclone: %s", e.Error)
			}
			return errs.Failedf("rclone %s: HTTP %d", path, res.StatusCode)
		}
		return json.Unmarshal(data, out)
	}
}

// localAuthURL finds the address "rclone authorize" listens on in its
// log ("Please go to the following link: http://127.0.0.1:53682/auth?state=...").
// It must carry a state: rclone also logs the bare redirect URL.
var localAuthURL = regexp.MustCompile(`http://(?:127\.0\.0\.1|localhost|\[::1\]):[0-9]+/[^\s"'?]*\?[^\s"']*state=[^\s"'&]+`)

var pasteBlock = regexp.MustCompile(`(?s)--->\s*(.*?)\s*<---End paste`)

// callbackOf is the redirect_uri of the provider's login URL: where the
// login sends the browser back to (a loopback address rclone listens on).
// Taking it from the login URL instead of assuming
// http://localhost:53682/ keeps the wizard working if rclone changes it.
func callbackOf(login *url.URL) (*url.URL, error) {
	cb, err := url.Parse(login.Query().Get("redirect_uri"))
	if err != nil || cb.Scheme != "http" || !loopback(cb.Hostname()) || cb.Port() == "" {
		return nil, errs.Failedf("the login address has no loopback redirect_uri")
	}
	return cb, nil
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

// matchesCallback reports whether the pasted address is the expected
// redirect (localhost and 127.0.0.1 are the same).
func matchesCallback(pasted, expected *url.URL) bool {
	return pasted.Scheme == "http" && loopback(pasted.Hostname()) && pasted.Port() == expected.Port() &&
		cleanPath(pasted.Path) == cleanPath(expected.Path)
}

// extractToken is what "rclone authorize" printed for config_token: the
// block between "--->" and "<---End paste", or else its last line.
func extractToken(stdout string) string {
	if m := pasteBlock.FindStringSubmatch(stdout); m != nil {
		return m[1]
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

type authorizeRun struct {
	cmd      *exec.Cmd
	done     chan struct{}
	exitErr  error
	mu       sync.Mutex
	stdout   bytes.Buffer
	log      bytes.Buffer
	local    *url.URL // where rclone listens
	login    string
	state    string
	callback *url.URL
	once     sync.Once
}

func (a *authorizeRun) LoginURL() string   { return a.login }
func (a *authorizeRun) State() string      { return a.state }
func (a *authorizeRun) Callback() *url.URL { return a.callback }
func (a *authorizeRun) Stop()              { a.once.Do(func() { stopGroup(a.cmd, a.done) }) }

// Deliver sends the pasted redirect to rclone (on the address it listens
// on) and returns the token it prints.
func (a *authorizeRun) Deliver(pasted *url.URL) (string, error) {
	target := url.URL{Scheme: "http", Host: a.local.Host, Path: cleanPath(pasted.Path), RawQuery: pasted.RawQuery}
	client := &http.Client{Timeout: 90 * time.Second}
	res, err := client.Get(target.String())
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	select {
	case <-a.done:
	case <-time.After(90 * time.Second):
		return "", errs.Failedf("rclone authorize did not finish")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	token := extractToken(a.stdout.String())
	if a.exitErr != nil || token == "" {
		return "", errs.Failedf("rclone authorize failed: %s", rcloneFatal(a.log.String()))
	}
	return token, nil
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// startAuthorize runs "rclone authorize ARGS --auth-no-open-browser",
// which waits for the OAuth redirect on a loopback address, and reads the
// provider's login URL from the local address rclone prints.
func startAuthorize(dir string, args []string) (rcloneAuth, error) {
	cmd := exec.Command("rclone", append(append([]string{"authorize"}, args...), "--auth-no-open-browser")...)
	cmd.Env = rcloneEnv(dir, "authorize.conf")
	a := &authorizeRun{cmd: cmd, done: make(chan struct{})}
	cmd.Stdout = lockedWriter{&a.mu, &a.stdout}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := startGroup(cmd); err != nil {
		return nil, err
	}
	found := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		sent := false
		for scanner.Scan() {
			line := scanner.Text()
			lockedWriter{&a.mu, &a.log}.Write([]byte(line + "\n"))
			if m := localAuthURL.FindString(line); m != "" && !sent {
				found <- m
				sent = true
			}
		}
		err := cmd.Wait()
		a.mu.Lock()
		a.exitErr = err
		a.mu.Unlock()
		close(a.done)
	}()
	var local string
	select {
	case local = <-found:
	case <-a.done:
		return nil, errs.Failedf("%s", rcloneFatal(a.log.String()))
	case <-time.After(15 * time.Second):
		a.Stop()
		return nil, errs.Failedf("rclone authorize printed no login link")
	}
	a.local, _ = url.Parse(local)
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(local)
	if err != nil {
		a.Stop()
		return nil, err
	}
	res.Body.Close()
	login, err := url.Parse(res.Header.Get("Location"))
	if err != nil || login.Scheme != "https" || login.Query().Get("state") == "" {
		a.Stop()
		return nil, errs.Failedf("rclone authorize gave no login address (HTTP %d)", res.StatusCode)
	}
	if a.callback, err = callbackOf(login); err != nil {
		a.Stop()
		return nil, err
	}
	a.login, a.state = login.String(), login.Query().Get("state")
	return a, nil
}

// rcloneFatal is the "Fatal error:" message in rclone's output, or its
// last lines.
func rcloneFatal(out string) string {
	if _, msg, ok := strings.Cut(out, "Fatal error: "); ok {
		return strings.TrimSpace(strings.SplitN(msg, "\n", 2)[0])
	}
	return lastLines(out, 3)
}
