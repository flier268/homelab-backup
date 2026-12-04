package install

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
)

func addTools(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0o755))
	}
}

func preinstalledTools() []string {
	return []string{"systemctl", "rsync", "restic", "rclone", "age", "btrfs", "findmnt", "runuser"}
}

func toolPath(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	addTools(t, dir, names...)
	t.Setenv("PATH", dir)
	return dir
}

func TestInstallSkipsPackageManagerWhenToolsExist(t *testing.T) {
	toolPath(t, append(preinstalledTools(), "apt-get")...)
	fake := runnertest.Install(t, &run)
	must(t, installPackages())
	if len(fake.Calls) != 0 {
		t.Fatalf("external commands = %q", fake.Argvs())
	}
}

func TestInstallSelectsPackageManagerAndInstallsOnlyMissingTools(t *testing.T) {
	for _, tc := range []struct {
		name     string
		managers []string
		want     [][]string
	}{
		{"apt-get", []string{"apt-get", "dnf", "zypper", "pacman"}, [][]string{{"apt-get", "update"}, {"apt-get", "install", "-y", "restic"}}},
		{"dnf", []string{"dnf", "zypper", "pacman"}, [][]string{{"dnf", "install", "-y", "restic"}}},
		{"zypper", []string{"zypper", "pacman"}, [][]string{{"zypper", "--non-interactive", "install", "restic"}}},
		{"pacman", []string{"pacman"}, [][]string{{"pacman", "-S", "--needed", "--noconfirm", "restic"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := toolPath(t, append([]string{"systemctl", "rsync", "rclone", "age", "btrfs", "findmnt", "runuser"}, tc.managers...)...)
			fake := runnertest.Install(t, &run)
			fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
				if reflect.DeepEqual(argv, tc.want[len(tc.want)-1]) {
					addTools(t, dir, "restic")
				}
				return runner.Result{}, nil
			}
			must(t, installPackages())
			install := tc.want[len(tc.want)-1]
			certificates := append(append([]string{}, install[:len(install)-1]...), "ca-certificates")
			want := append(tc.want, certificates)
			if !reflect.DeepEqual(fake.Argvs(), want) {
				t.Fatalf("commands = %q, want %q", fake.Argvs(), want)
			}
		})
	}
}

func TestInstallBootstrapsRequiredAndRecommendedPackages(t *testing.T) {
	dir := toolPath(t, "systemctl", "apt-get")
	fake := runnertest.Install(t, &run)
	want := [][]string{
		{"apt-get", "update"},
		{"apt-get", "install", "-y", "rsync", "restic"},
		{"apt-get", "install", "-y", "rclone"},
		{"apt-get", "install", "-y", "age"},
		{"apt-get", "install", "-y", "btrfs-progs"},
		{"apt-get", "install", "-y", "util-linux"},
		{"apt-get", "install", "-y", "ca-certificates"},
	}
	provided := map[string][]string{
		"restic": {"rsync", "restic"}, "rclone": {"rclone"}, "age": {"age"},
		"btrfs-progs": {"btrfs"}, "util-linux": {"findmnt", "runuser"},
	}
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		addTools(t, dir, provided[argv[len(argv)-1]]...)
		return runner.Result{}, nil
	}
	var stderr bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &stderr))
	must(t, installPackages())
	if !reflect.DeepEqual(fake.Argvs(), want) || stderr.Len() != 0 {
		t.Fatalf("commands = %q, want %q; stderr = %q", fake.Argvs(), want, stderr.String())
	}
}

func TestInstallRecommendedFailureWarnsAndContinues(t *testing.T) {
	dir := toolPath(t, "systemctl", "rsync", "restic", "btrfs", "findmnt", "runuser", "dnf")
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		switch argv[len(argv)-1] {
		case "rclone":
			return runner.Result{}, &runner.CommandError{Cmd: argv, ReturnCode: 1}
		case "age":
			addTools(t, dir, "age")
		}
		return runner.Result{}, nil
	}
	var stderr bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &stderr))
	must(t, installPackages())
	want := [][]string{{"dnf", "install", "-y", "rclone"}, {"dnf", "install", "-y", "age"}, {"dnf", "install", "-y", "ca-certificates"}}
	if !reflect.DeepEqual(fake.Argvs(), want) || strings.Count(stderr.String(), "WARNING:") != 1 ||
		!strings.Contains(stderr.String(), "rclone (rclone repositories and setup wizard)") ||
		strings.Contains(stderr.String(), "age (") {
		t.Fatalf("commands = %q, stderr = %q", fake.Argvs(), stderr.String())
	}
}

func TestInstallUsesZypperBtrfsPackageName(t *testing.T) {
	dir := toolPath(t, "systemctl", "rsync", "restic", "rclone", "age", "findmnt", "runuser", "zypper")
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if argv[len(argv)-1] == "btrfsprogs" {
			addTools(t, dir, "btrfs")
		}
		return runner.Result{}, nil
	}
	must(t, installPackages())
	want := [][]string{{"zypper", "--non-interactive", "install", "btrfsprogs"}, {"zypper", "--non-interactive", "install", "ca-certificates"}}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatalf("commands = %q, want %q", fake.Argvs(), want)
	}
}

func TestInstallInterruptDuringRecommendedPackageAborts(t *testing.T) {
	toolPath(t, "systemctl", "rsync", "restic", "dnf")
	fake := runnertest.Install(t, &run)
	errs.Interrupt()
	fake.Push(runner.Result{}, errs.TakeInterrupt())
	if err := installPackages(); !errs.Is(err, errs.UserInterrupt) || len(fake.Calls) != 1 {
		t.Fatalf("error = %v, commands = %q", err, fake.Argvs())
	}
}

func TestInstallReportsMissingRequiredToolsWithoutPackageManager(t *testing.T) {
	toolPath(t, "systemctl")
	fake := runnertest.Install(t, &run)
	err := installPackages()
	if err == nil || !strings.Contains(err.Error(), "rsync, restic") ||
		!strings.Contains(err.Error(), "No supported package manager") || len(fake.Calls) != 0 {
		t.Fatalf("error = %v, commands = %q", err, fake.Argvs())
	}
}

func TestInstallKeepsSystemdRequirement(t *testing.T) {
	toolPath(t, "rsync", "restic", "dnf")
	fake := runnertest.Install(t, &run)
	err := installPackages()
	if err == nil || !strings.Contains(err.Error(), "systemd is required") || len(fake.Calls) != 0 {
		t.Fatalf("error = %v, commands = %q", err, fake.Argvs())
	}
}

func TestInstallPackageFailureExplainsRecovery(t *testing.T) {
	for _, tc := range []struct {
		manager, hint string
		want          []string
	}{
		{"dnf", "may require EPEL", []string{"dnf", "install", "-y", "restic"}},
		{"pacman", "run sudo pacman -Syu yourself", []string{"pacman", "-S", "--needed", "--noconfirm", "restic"}},
	} {
		t.Run(tc.manager, func(t *testing.T) {
			toolPath(t, "systemctl", "rsync", tc.manager)
			var stderr bytes.Buffer
			t.Cleanup(stdio.Swap(nil, &stderr))
			fake := runnertest.Install(t, &run)
			fake.Push(runner.Result{}, &runner.CommandError{Cmd: tc.want, ReturnCode: 1, Stderr: "package unavailable"})
			if err := installPackages(); err == nil {
				t.Fatal("package manager failure was ignored")
			}
			for _, want := range []string{"required commands: restic", "install them manually", tc.hint, "package unavailable"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q missing %q", stderr.String(), want)
				}
			}
			if !reflect.DeepEqual(fake.Argvs(), [][]string{tc.want}) {
				t.Fatalf("commands = %q", fake.Argvs())
			}
		})
	}
}

func TestInstallVerifiesToolsAfterPackageManagerReturns(t *testing.T) {
	toolPath(t, "systemctl", "rsync", "zypper")
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, nil)
	err := installPackages()
	if err == nil || !strings.Contains(err.Error(), "still missing from PATH: restic") {
		t.Fatalf("error = %v", err)
	}
}

func TestZypperPackageNames(t *testing.T) {
	got := toolPackages(recommendedTools, "zypper")
	want := []string{"rclone", "age", "btrfsprogs", "util-linux-systemd", "util-linux"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("zypper packages = %q, want %q", got, want)
	}
}
