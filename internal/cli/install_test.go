package cli

import (
	"strings"
	"testing"
)

func TestInstallAndUninstallRunAsRootWithoutConfigOrLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &interruptOnTermination, func() {})
	refuseLock(t)
	patch(t, &cfg, nil)
	installs := 0
	var purges []bool
	patch(t, &cmdInstall, func() error { installs++; return nil })
	patch(t, &cmdUninstall, func(purge bool) error { purges = append(purges, purge); return nil })
	for _, argv := range [][]string{{"install"}, {"uninstall"}, {"uninstall", "--purge"}} {
		if code := Main(argv); code != 0 {
			t.Fatalf("%v: exit %d", argv, code)
		}
	}
	if installs != 1 || len(purges) != 2 || purges[0] || !purges[1] {
		t.Fatalf("installs=%d purges=%v", installs, purges)
	}
}

func TestInstallAndUninstallRequireRoot(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	patch(t, &cmdInstall, func() error { t.Error("install ran"); return nil })
	patch(t, &cmdUninstall, func(bool) error { t.Error("uninstall ran"); return nil })
	for _, cmd := range []string{"install", "uninstall"} {
		_, errOut := capture(t)
		if code := Main([]string{cmd}); code != 1 || !strings.Contains(errOut.String(), "must run as root") {
			t.Fatalf("%s: exit %d, %q", cmd, code, errOut.String())
		}
	}
}

// Replaces TestUninstallerHelpDoesNotRequireRoot (uninstall.sh --help).
func TestUninstallerHelpDoesNotRequireRoot(t *testing.T) {
	patch(t, &geteuid, func() int { t.Error("root check reached"); return 1000 })
	out, _ := capture(t)
	if code := Main([]string{"uninstall", "--help"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"usage: backupctl uninstall [-h] [--purge]", "/srv", "/etc/homelab-backup"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help lacks %q:\n%s", want, out.String())
		}
	}
}

func TestOnlyInstallAndUninstallSkipTheReleaseLease(t *testing.T) {
	for argv, want := range map[string]bool{
		"install": true, "uninstall --purge": true, "": false, "backup": false,
		"upgrade": false, "config backup": false, "--version": false,
	} {
		if got := ManagesReleases(strings.Fields(argv)); got != want {
			t.Errorf("ManagesReleases(%q) = %v", argv, got)
		}
	}
}
