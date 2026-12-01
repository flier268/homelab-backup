package docs

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests run the real launcher search against scripts in a private
// PATH, as webbrowser.open would find them. Each fake logs its name and
// arguments to $FAKE_LOG; "sleeper" fakes stay alive for a while like a
// browser that has started.

type fakeBin struct {
	dir string
	log string
}

func newFakeBin(t *testing.T) *fakeBin {
	t.Helper()
	f := &fakeBin{dir: t.TempDir(), log: filepath.Join(t.TempDir(), "log")}
	t.Setenv("PATH", f.dir)
	t.Setenv("FAKE_LOG", f.log)
	for _, name := range []string{"DISPLAY", "WAYLAND_DISPLAY", "TERM", "XDG_CURRENT_DESKTOP",
		"GNOME_DESKTOP_SESSION_ID", "KDE_FULL_SESSION", "BROWSER"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	return f
}

// add installs an executable script; body runs after the logging line.
func (f *fakeBin) add(t *testing.T, name, body string) {
	t.Helper()
	script := "#!/bin/sh\necho \"" + filepath.Base(name) + " $*\" >> \"$FAKE_LOG\"\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// calls returns the logged invocations once at least min of them exist
// (detached launchers log after webbrowserOpen has returned), or whatever
// there is after three seconds.
func (f *fakeBin) calls(t *testing.T, min int) []string {
	t.Helper()
	var lines []string
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		data, err := os.ReadFile(f.log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		lines = nil
		if text := strings.TrimSpace(string(data)); text != "" {
			lines = strings.Split(text, "\n")
		}
		if len(lines) >= min || time.Now().After(deadline) {
			return lines
		}
	}
}

const sleeper = "/bin/sleep 2"

const url = "file:///x/GUIDE.html"

func TestNoLauncherAtAllIsNotOpened(t *testing.T) {
	newFakeBin(t)
	opened, err := webbrowserOpen(url)
	if opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
}

func TestGUILaunchersNeedADisplay(t *testing.T) {
	f := newFakeBin(t)
	f.add(t, "xdg-open", sleeper)
	if opened, _ := webbrowserOpen(url); opened {
		t.Fatal("xdg-open used without DISPLAY or WAYLAND_DISPLAY")
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"xdg-open " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestRegistryOrderFollowsCPython(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	t.Setenv("TERM", "xterm")
	t.Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
	t.Setenv("KDE_FULL_SESSION", "true")
	for _, name := range []string{
		"lynx", "w3m", "links", "elinks", "www-browser", // console
		"microsoft-edge", "opera", "chromium-browser", "chromium", "chrome", "google-chrome",
		"epiphany", "konqueror", "mozilla", "firefox", "iceweasel", "x-www-browser",
		"kfmclient", "gvfs-open", "gio", "xdg-open", "seamonkey", "mozilla-firefox",
	} {
		f.add(t, name, "exit 1")
	}
	got := buildRegistry().order
	want := []string{
		"xdg-open", "gio", "gvfs-open", "kfmclient", "x-www-browser",
		"firefox", "iceweasel", "seamonkey", "mozilla-firefox", "mozilla",
		"konqueror", "epiphany",
		"google-chrome", "chrome", "chromium", "chromium-browser",
		"opera", "microsoft-edge",
		"www-browser", "links", "elinks", "lynx", "w3m",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order\n got %v\nwant %v", got, want)
	}
	// kfm wins over konqueror when present.
	f.add(t, "kfm", "exit 1")
	if got := buildRegistry().order; !slices.Contains(got, "kfm") || slices.Contains(got, "konqueror") {
		t.Fatalf("order %v", got)
	}
}

func TestBackgroundLauncherSucceedsWhileRunning(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	f.add(t, "xdg-open", sleeper)
	f.add(t, "firefox", sleeper)
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"xdg-open " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestXdgSettingsPreferredBrowserGoesFirst(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	f.add(t, "xdg-settings", "echo firefox.desktop")
	f.add(t, "xdg-open", sleeper)
	f.add(t, "firefox", sleeper)
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	// firefox is the desktop's preferred browser, so it precedes xdg-open;
	// its remote attempt is still running after the wait.
	calls := f.calls(t, 2)
	if len(calls) < 2 || calls[0] != "xdg-settings get default-web-browser" || calls[1] != "firefox "+url {
		t.Fatalf("calls %v", calls)
	}
}

func TestMozillaRemoteAttemptThenDirect(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	// First call (remote) exits 1; the second (direct) stays running.
	f.add(t, "firefox", "if [ -e \"$FAKE_LOG.seen\" ]; then "+sleeper+"; else : > \"$FAKE_LOG.seen\"; exit 1; fi")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"firefox " + url, "firefox " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestMozillaRemoteSuccessIsEnough(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	f.add(t, "firefox", "exit 0")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"firefox " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestConsoleBrowsersNeedATerm(t *testing.T) {
	f := newFakeBin(t)
	f.add(t, "www-browser", "exit 0")
	if opened, _ := webbrowserOpen(url); opened {
		t.Fatal("console browser used without TERM")
	}
	t.Setenv("TERM", "xterm")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"www-browser " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestConsoleBrowserFailureFallsThroughToTheNext(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("TERM", "xterm")
	f.add(t, "www-browser", "exit 3")
	f.add(t, "links", "exit 0")
	f.add(t, "lynx", "exit 0")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"www-browser " + url, "links " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestBrowserVariableOverridesTheOrder(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	f.add(t, "xdg-open", sleeper)
	f.add(t, "mybrowser", "exit 0")
	t.Setenv("BROWSER", "mybrowser")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"mybrowser " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestBrowserVariableCommandLineWithPlaceholder(t *testing.T) {
	f := newFakeBin(t)
	f.add(t, "mybrowser", "exit 0")
	t.Setenv("BROWSER", "mybrowser --new-tab '%s' --flag")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"mybrowser --new-tab " + url + " --flag"}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestBrowserVariableAmpersandRunsInBackground(t *testing.T) {
	f := newFakeBin(t)
	f.add(t, "mybrowser", sleeper)
	t.Setenv("BROWSER", "mybrowser %s &")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"mybrowser " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestBrowserVariableTriesChoicesInOrder(t *testing.T) {
	f := newFakeBin(t)
	f.add(t, "first", "exit 1")
	f.add(t, "second", "exit 0")
	t.Setenv("BROWSER", "first:second")
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"first " + url, "second " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestBrowserVariableForUnknownCommandIsNotOpened(t *testing.T) {
	newFakeBin(t)
	t.Setenv("BROWSER", "no-such-browser")
	opened, err := webbrowserOpen(url)
	if opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
}

func TestKonquerorUsesKfmclient(t *testing.T) {
	f := newFakeBin(t)
	t.Setenv("DISPLAY", ":0")
	t.Setenv("KDE_FULL_SESSION", "true")
	f.add(t, "kfmclient", "exit 9") // its exit status has no meaning
	opened, err := webbrowserOpen(url)
	if !opened || err != nil {
		t.Fatalf("%v %v", opened, err)
	}
	if want := []string{"kfmclient openURL " + url}; !reflect.DeepEqual(f.calls(t, len(want)), want) {
		t.Fatalf("calls %v", f.calls(t, 0))
	}
}

func TestLeadingDashURLIsRefused(t *testing.T) {
	newFakeBin(t)
	if _, err := webbrowserOpen("-x"); err == nil {
		t.Fatal("want ValueError")
	}
}

func TestShlexSplit(t *testing.T) {
	for in, want := range map[string][]string{
		"a b  c":         {"a", "b", "c"},
		`a "b c" 'd e'`:  {"a", "b c", "d e"},
		`a\ b c`:         {"a b", "c"},
		`x "q\"r" 'a\b'`: {"x", `q"r`, `a\b`},
		"firefox %s &":   {"firefox", "%s", "&"},
		`pre"in"post`:    {"prein" + "post"},
		"":               nil,
		`''`:             {""},
	} {
		if got := shlexSplit(in); !reflect.DeepEqual(got, want) {
			t.Errorf("shlexSplit(%q) = %q, want %q", in, got, want)
		}
	}
}
