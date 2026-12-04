package install

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

type installTool struct {
	command, pkg, zypperPkg, feature string
}

var requiredTools = []installTool{
	{command: "rsync", pkg: "rsync"},
	{command: "restic", pkg: "restic"},
}

var recommendedTools = []installTool{
	{command: "rclone", pkg: "rclone", feature: "rclone repositories and setup wizard"},
	{command: "age", pkg: "age", feature: "config export and import"},
	{command: "btrfs", pkg: "btrfs-progs", zypperPkg: "btrfsprogs", feature: "Btrfs sources"},
	// Fedora's util-linux contains runuser and depends on util-linux-core for
	// findmnt; openSUSE ships findmnt in util-linux-systemd.
	{command: "findmnt", pkg: "util-linux", zypperPkg: "util-linux-systemd", feature: "Btrfs sources"},
	{command: "runuser", pkg: "util-linux", feature: "config export as another user"},
}

func missingTools(tools []installTool) []installTool {
	var missing []installTool
	for _, tool := range tools {
		if _, err := exec.LookPath(tool.command); err != nil {
			missing = append(missing, tool)
		}
	}
	return missing
}

func toolNames(tools []installTool) []string {
	var names []string
	for _, tool := range tools {
		names = append(names, tool.command)
	}
	return names
}

func toolPackages(tools []installTool, manager string) []string {
	var packages []string
	for _, tool := range tools {
		pkg := tool.pkg
		if manager == "zypper" && tool.zypperPkg != "" {
			pkg = tool.zypperPkg
		}
		if !slices.Contains(packages, pkg) {
			packages = append(packages, pkg)
		}
	}
	return packages
}

func installPackages() error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fail("systemd is required: systemctl was not found on PATH")
	}
	required, recommended := missingTools(requiredTools), missingTools(recommendedTools)
	if len(required) == 0 && len(recommended) == 0 {
		return nil
	}
	for _, install := range [][]string{
		{"apt-get", "install", "-y"},
		{"dnf", "install", "-y"},
		{"zypper", "--non-interactive", "install"},
		{"pacman", "-S", "--needed", "--noconfirm"},
	} {
		manager := install[0]
		if _, err := exec.LookPath(manager); err != nil {
			continue
		}
		if manager == "apt-get" {
			if err := quiet("apt-get", "update"); err != nil {
				if len(required) > 0 || errs.Is(err, errs.UserInterrupt) {
					return packageInstallError(manager, toolNames(required), err)
				}
				warnMissingRecommended(recommended, true, "apt-get update failed. ")
				return nil
			}
		}
		if len(required) > 0 {
			if err := quiet(append(install, toolPackages(required, manager)...)...); err != nil {
				return packageInstallError(manager, toolNames(required), err)
			}
			if stillMissing := missingTools(required); len(stillMissing) > 0 {
				return fail("%s completed but required commands are still missing from PATH: %s. Install them manually or fix PATH",
					manager, strings.Join(toolNames(stillMissing), ", "))
			}
		}
		return installRecommended(install)
	}
	if len(required) > 0 {
		return fail("missing required commands: %s. No supported package manager found; install them manually and rerun backupctl install",
			strings.Join(toolNames(required), ", "))
	}
	warnMissingRecommended(recommended, false, "No supported package manager found. ")
	return nil
}

func installRecommended(install []string) error {
	for _, pkg := range toolPackages(missingTools(recommendedTools), install[0]) {
		if err := quiet(append(install, pkg)...); errs.Is(err, errs.UserInterrupt) {
			return err
		}
	}
	// The package manager is already in use and CA certificates have no PATH probe.
	err := quiet(append(install, "ca-certificates")...)
	if errs.Is(err, errs.UserInterrupt) {
		return err
	}
	warnMissingRecommended(missingTools(recommendedTools), err != nil, "")
	return nil
}

func warnMissingRecommended(missing []installTool, missingCA bool, context string) {
	var details []string
	for _, tool := range missing {
		details = append(details, fmt.Sprintf("%s (%s)", tool.command, tool.feature))
	}
	if missingCA {
		details = append(details, "ca-certificates (HTTPS connections)")
	}
	if len(details) > 0 {
		warn("%sRecommended dependencies unavailable: %s. Enable the repository that provides them or install them manually",
			context, strings.Join(details, ", "))
	}
}

func packageInstallError(manager string, missing []string, err error) error {
	if errs.Is(err, errs.UserInterrupt) {
		return err
	}
	message := fmt.Sprintf("%s failed to install required commands: %s. Enable the repository that provides them or install them manually",
		manager, strings.Join(missing, ", "))
	switch manager {
	case "dnf":
		message += ". On RHEL-compatible systems, restic may require EPEL"
	case "pacman":
		message += ". If the sync database is stale, run sudo pacman -Syu yourself and retry"
	}
	if commandErr, ok := runner.AsCommandError(err); ok {
		runner.PrintCommandFailure(commandErr, message)
		return commandErr
	}
	return fail("%s: %v", message, err)
}
