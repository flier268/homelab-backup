package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStartXdgOpenRunsTheLauncherWithTheURL(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	script := "#!/bin/sh\necho \"$*\" > \"$FAKE_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("FAKE_LOG", log)
	if err := startXdgOpen("file:///x/GUIDE.html"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, _ := os.ReadFile(log); strings.TrimSpace(string(data)) == "file:///x/GUIDE.html" {
			return
		}
	}
	t.Fatal("xdg-open was not run with the URL")
}

func TestStartXdgOpenFailsWhenMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := startXdgOpen("file:///x"); err == nil {
		t.Fatal("want an error")
	}
}
