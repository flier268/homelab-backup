package web

import (
	"bufio"
	"bytes"
	"context"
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

// startRcd runs "rclone rcd" on dir/rc.sock (dir is 0700, so only root
// can connect) without authentication.
func startRcd(dir string) (rcCall, func(), error) {
	sock := filepath.Join(dir, "rc.sock")
	cmd := exec.Command("rclone", "rcd", "--rc-addr", "unix://"+sock, "--rc-no-auth")
	cmd.Env = rcloneEnv(dir, "rclone.conf")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := startGroup(cmd); err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	stop := func() { stopGroup(cmd, done) }
	for deadline := time.Now().Add(10 * time.Second); ; {
		if info, err := os.Lstat(sock); err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		select {
		case <-done:
			return nil, nil, errs.Failedf("rclone rcd exited: %s", strings.TrimSpace(stderr.String()))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			stop()
			return nil, nil, errs.Failedf("rclone rcd did not open %s (rclone too old?)", sock)
		}
	}
	client := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	call := func(path string, in, out any) error {
		body, _ := json.Marshal(in)
		res, err := client.Post("http://rclone/"+path, "application/json", bytes.NewReader(body))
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
	return call, stop, nil
}

// localAuthURL finds the address "rclone authorize" listens on in its
// log ("Please go to the following link: http://127.0.0.1:53682/auth?...").
var localAuthURL = regexp.MustCompile(`http://(?:127\.0\.0\.1|localhost|\[::1\]):[0-9]+/[^\s"']*`)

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
