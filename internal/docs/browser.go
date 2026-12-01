package docs

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// This file ports what docs.open_docs gets from Python's webbrowser module
// on Linux: webbrowser.open(url) with new=0 and autoraise=True, following
// CPython 3.15's register_standard_browsers / register_X_browsers and the
// browser classes. Go has no equivalent, so the launcher table and the way
// each launcher is started are reproduced.
//
// Differences from CPython that remain:
//   - webbrowser.Error is only raised for an unknown name, which cannot
//     happen with the names this code registers; see get.
//   - The "is the background process still running" test (Popen.poll() is
//     None right after the fork) is done with a non-blocking wait4 right
//     after Start, as CPython does.
//   - Python versions before 3.13 do not ask "xdg-settings get
//     default-web-browser" for the preferred browser; this code does.

// WebbrowserError is webbrowser.Error.
var WebbrowserError = errs.NewKind("Error", errs.Exception)

type browserKind int

const (
	kindGeneric    browserKind = iota // GenericBrowser: run, wait, exit status 0 means success
	kindBackground                    // BackgroundBrowser: start detached
	kindUnix                          // UnixBrowser subclasses: remote attempt, then direct
	kindKonqueror
)

// browser is one registered launcher instance.
type browser struct {
	kind     browserKind
	name     string
	args     []string // GenericBrowser/BackgroundBrowser argument template ("%s" is the URL)
	basename string

	// UnixBrowser parameters (remote_args, remote_action, background,
	// redirect_stdout).
	remoteArgs     []string
	remoteAction   string
	background     bool
	redirectStdout bool
}

// newGeneric is GenericBrowser(name) for a command name: the URL is its
// only argument.
func newGeneric(name string) *browser {
	return &browser{kind: kindGeneric, name: name, args: []string{"%s"}, basename: filepath.Base(name)}
}

// newGenericList is GenericBrowser([name, args...]).
func newGenericList(words []string) *browser {
	b := &browser{kind: kindGeneric, name: words[0], args: words[1:]}
	b.basename = filepath.Base(b.name)
	return b
}

func newBackground(name string) *browser {
	b := newGeneric(name)
	b.kind = kindBackground
	return b
}

func newBackgroundList(words []string) *browser {
	b := newGenericList(words)
	b.kind = kindBackground
	return b
}

// newUnix builds a UnixBrowser: Mozilla, Epiphany, Chrome, Opera, Edge
// share remote_args ["%action", "%s"] with different actions; Elinks has
// its own.
func newUnix(name, action string) *browser {
	return &browser{
		kind: kindUnix, name: name, basename: filepath.Base(name), args: []string{"%s"},
		remoteArgs: []string{"%action", "%s"}, remoteAction: action,
		background: true, redirectStdout: true,
	}
}

type registry struct {
	order     []string
	browsers  map[string]*browser
	preferred string // _os_preferred_browser
}

// register is webbrowser.register(name, klass, instance, preferred=...).
func (r *registry) register(name string, instance *browser, preferred bool) {
	r.browsers[strings.ToLower(name)] = instance
	if preferred || (r.preferred != "" && name+".desktop" == r.preferred) {
		r.order = append([]string{name}, r.order...)
	} else {
		r.order = append(r.order, name)
	}
}

// which is shutil.which for a command name.
func which(cmd string) bool {
	executable := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	if strings.Contains(cmd, "/") {
		return executable(cmd)
	}
	path, ok := os.LookupEnv("PATH")
	if !ok {
		path = "/bin:/usr/bin" // os.defpath
	}
	for _, dir := range strings.Split(path, ":") {
		if dir == "" {
			continue
		}
		if executable(filepath.Join(dir, cmd)) {
			return true
		}
	}
	return false
}

// buildRegistry is register_standard_browsers for Linux.
func buildRegistry() *registry {
	r := &registry{browsers: map[string]*browser{}}
	if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		// Python ignores FileNotFoundError, CalledProcessError,
		// PermissionError and NotADirectoryError here.
		if out, err := exec.Command("xdg-settings", "get", "default-web-browser").Output(); err == nil {
			r.preferred = strings.TrimSpace(string(out))
		}
		r.registerXBrowsers()
	}
	if os.Getenv("TERM") != "" {
		if which("www-browser") {
			r.register("www-browser", newGeneric("www-browser"), false)
		}
		if which("links") {
			r.register("links", newGeneric("links"), false)
		}
		if which("elinks") {
			elinks := newUnix("elinks", "")
			elinks.remoteArgs = []string{"-remote", "openURL(%s%action)"}
			elinks.background = false
			elinks.redirectStdout = false
			r.register("elinks", elinks, false)
		}
		if which("lynx") {
			r.register("lynx", newGeneric("lynx"), false)
		}
		if which("w3m") {
			r.register("w3m", newGeneric("w3m"), false)
		}
	}
	// The BROWSER variable overrides the order.
	if value, ok := os.LookupEnv("BROWSER"); ok {
		choices := strings.Split(value, ":")
		for i := len(choices) - 1; i >= 0; i-- {
			cmdline := choices[i]
			if !strings.ContainsAny(cmdline, " \t") {
				if command, found := r.browsers[strings.ToLower(cmdline)]; found && command.kind != kindGeneric && command.kind != kindBackground {
					// BackgroundBrowser is a GenericBrowser subclass.
					r.order = append([]string{strings.ToLower(cmdline)}, r.order...)
					continue
				}
			}
			if cmdline != "" && r.synthesize(cmdline, true) == nil {
				r.register(cmdline, newGeneric(cmdline), true)
			}
		}
	}
	return r
}

// registerXBrowsers is register_X_browsers.
func (r *registry) registerXBrowsers() {
	if which("xdg-open") {
		r.register("xdg-open", newBackground("xdg-open"), false)
	}
	if which("gio") {
		r.register("gio", newBackgroundList([]string{"gio", "open", "--", "%s"}), false)
	}
	desktops := strings.Split(os.Getenv("XDG_CURRENT_DESKTOP"), ":")
	contains := func(name string) bool {
		for _, d := range desktops {
			if d == name {
				return true
			}
		}
		return false
	}
	_, gnomeSession := os.LookupEnv("GNOME_DESKTOP_SESSION_ID")
	if (contains("GNOME") || gnomeSession) && which("gvfs-open") {
		r.register("gvfs-open", newBackground("gvfs-open"), false)
	}
	_, kdeSession := os.LookupEnv("KDE_FULL_SESSION")
	if (contains("KDE") || kdeSession) && which("kfmclient") {
		r.register("kfmclient", &browser{kind: kindKonqueror, name: "kfmclient", basename: "kfmclient"}, false)
	}
	if which("x-www-browser") {
		r.register("x-www-browser", newBackground("x-www-browser"), false)
	}
	for _, name := range []string{"firefox", "iceweasel", "seamonkey", "mozilla-firefox", "mozilla"} {
		if which(name) {
			r.register(name, newUnix(name, ""), false)
		}
	}
	if which("kfm") {
		r.register("kfm", &browser{kind: kindKonqueror, name: "kfm", basename: "kfm"}, false)
	} else if which("konqueror") {
		r.register("konqueror", &browser{kind: kindKonqueror, name: "konqueror", basename: "konqueror"}, false)
	}
	if which("epiphany") {
		r.register("epiphany", newUnix("epiphany", "-n"), false)
	}
	for _, name := range []string{"google-chrome", "chrome", "chromium", "chromium-browser"} {
		if which(name) {
			r.register(name, newUnix(name, ""), false)
		}
	}
	if which("opera") {
		r.register("opera", newUnix("opera", ""), false)
	}
	if which("microsoft-edge") {
		r.register("microsoft-edge", newUnix("microsoft-edge", ""), false)
	}
}

// synthesize is webbrowser._synthesize: clone a known controller for a
// command given as a path or with arguments. nil means [None, None].
func (r *registry) synthesize(name string, preferred bool) *browser {
	fields := strings.Fields(name)
	if len(fields) == 0 || !which(fields[0]) {
		return nil
	}
	base := filepath.Base(fields[0])
	controller := r.browsers[strings.ToLower(base)]
	if controller == nil || strings.ToLower(base) != controller.basename {
		return nil
	}
	clone := *controller
	clone.name = name
	clone.basename = filepath.Base(name)
	r.register(name, &clone, preferred)
	return &clone
}

// get is webbrowser.get(name) for one name from the try order.
func (r *registry) get(name string) (*browser, error) {
	if strings.Contains(name, "%s") {
		parts := shlexSplit(name)
		if len(parts) > 0 && parts[len(parts)-1] == "&" {
			return newBackgroundList(parts[:len(parts)-1]), nil
		}
		return newGenericList(parts), nil
	}
	if b, ok := r.browsers[strings.ToLower(name)]; ok {
		return b, nil
	}
	if b := r.synthesize(name, false); b != nil {
		return b, nil
	}
	return nil, errs.New(WebbrowserError, "could not locate runnable browser")
}

// webbrowserOpen is webbrowser.open(url): the first registered launcher
// that reports success wins.
func webbrowserOpen(url string) (bool, error) {
	if strings.HasPrefix(strings.TrimLeft(url, " \t\n\r\v\f"), "-") {
		return false, errs.Value("Invalid URL (leading dash disallowed): %s", errs.PyRepr(url))
	}
	r := buildRegistry()
	for _, name := range append([]string(nil), r.order...) {
		b, err := r.get(name)
		if err != nil {
			return false, err
		}
		opened, err := b.open(url)
		if err != nil {
			return false, err
		}
		if opened {
			return true, nil
		}
	}
	return false, nil
}

func substitute(args []string, url string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = strings.ReplaceAll(arg, "%s", url)
	}
	return out
}

// open dispatches on the launcher class.
func (b *browser) open(url string) (bool, error) {
	switch b.kind {
	case kindGeneric:
		// subprocess.Popen(cmdline, close_fds=True); not p.wait(); OSError is False.
		cmd := exec.Command(b.name, substitute(b.args, url)...)
		inherit(cmd)
		if cmd.Start() != nil {
			return false, nil
		}
		return cmd.Wait() == nil, nil
	case kindBackground:
		cmd := exec.Command(b.name, substitute(b.args, url)...)
		inherit(cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if cmd.Start() != nil {
			return false, nil
		}
		return stillRunning(cmd), nil
	case kindUnix:
		return b.openUnix(url)
	}
	return b.openKonqueror(url), nil
}

// openUnix is UnixBrowser.open: a "remote" attempt that is given five
// seconds, then, if it failed, a direct start. As in CPython, a failure to
// start the process is an OSError for the caller.
func (b *browser) openUnix(url string) (bool, error) {
	var args []string
	for _, arg := range b.remoteArgs {
		arg = strings.ReplaceAll(strings.ReplaceAll(arg, "%action", b.remoteAction), "%s", url)
		if arg != "" {
			args = append(args, arg)
		}
	}
	ok, err := b.invoke(args, true)
	if err != nil || ok {
		return ok, err
	}
	return b.invoke(substitute(b.args, url), false)
}

func (b *browser) invoke(args []string, remote bool) (bool, error) {
	cmd := exec.Command(b.name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if remote || b.background {
		// stdin/stdout/stderr are all DEVNULL (Go's default for nil).
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	} else {
		cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
		if b.redirectStdout {
			cmd.Stdout = nil
		} else {
			cmd.Stdout = os.Stdout
		}
	}
	if err := cmd.Start(); err != nil {
		return false, startFailure(err, b.name)
	}
	switch {
	case remote:
		// Wait at most five seconds; a process that is still running has
		// (hopefully) started a new instance.
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			return err == nil, nil
		case <-time.After(5 * time.Second):
			return true, nil
		}
	case b.background:
		return stillRunning(cmd), nil
	}
	return cmd.Wait() == nil, nil
}

// openKonqueror is Konqueror.open: kfmclient, then konqueror, then kfm.
func (b *browser) openKonqueror(url string) bool {
	run := func(name string, args []string, detach bool) (*exec.Cmd, bool) {
		cmd := exec.Command(name, args...)
		if detach {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		return cmd, cmd.Start() == nil
	}
	if cmd, ok := run("kfmclient", []string{"openURL", url}, false); ok {
		_ = cmd.Wait() // kfmclient's return code has no meaning
		return true
	}
	if cmd, ok := run("konqueror", []string{"--silent", url}, true); ok && stillRunning(cmd) {
		return true
	}
	cmd, ok := run("kfm", []string{"-d", url}, true)
	return ok && stillRunning(cmd)
}

// inherit gives the child the parent's standard streams (Popen without
// stdin/stdout/stderr arguments; Go would use /dev/null).
func inherit(cmd *exec.Cmd) {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
}

// stillRunning is Popen.poll() is None: a non-blocking wait right after the
// start. An exited child has been reaped by this call.
func stillRunning(cmd *exec.Cmd) bool {
	var status syscall.WaitStatus
	pid, err := syscall.Wait4(cmd.Process.Pid, &status, syscall.WNOHANG, nil)
	return err == nil && pid == 0
}

// startFailure is the OSError Popen raises when the program cannot be
// started.
func startFailure(err error, name string) error {
	var errno syscall.Errno
	switch {
	case errors.As(err, &errno):
		return errs.OSErrorFor(errno, name)
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return errs.OSErrorFor(syscall.ENOENT, name)
	case errors.Is(err, fs.ErrPermission):
		return errs.OSErrorFor(syscall.EACCES, name)
	}
	return errs.Errorf(errs.OSError, "%w", err)
}

// shlexSplit is shlex.split(s) (POSIX mode): whitespace separates words,
// single quotes are literal, double quotes allow backslash escapes of
// "\\", '"', '$' and '`', and a backslash outside quotes escapes the next
// character.
func shlexSplit(s string) []string {
	var words []string
	var current []rune
	inWord := false
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				words = append(words, string(current))
				current, inWord = nil, false
			}
		case c == '\\' && i+1 < len(runes):
			i++
			current, inWord = append(current, runes[i]), true
		case c == '\'':
			inWord = true
			for i++; i < len(runes) && runes[i] != '\''; i++ {
				current = append(current, runes[i])
			}
		case c == '"':
			inWord = true
			for i++; i < len(runes) && runes[i] != '"'; i++ {
				if runes[i] == '\\' && i+1 < len(runes) && strings.ContainsRune("\\\"$`", runes[i+1]) {
					i++
				}
				current = append(current, runes[i])
			}
		default:
			current, inWord = append(current, c), true
		}
	}
	if inWord {
		words = append(words, string(current))
	}
	return words
}
