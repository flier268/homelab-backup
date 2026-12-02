package configops

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Restore is "backupctl config restore": decrypt an encrypted recovery
// archive with a pasted SSH private key, validate it, and replace the live
// configuration as one directory generation, under the global operation
// locks of both the live and the restored config.
func Restore(args []string) error {
	assumeYes := false
	var rest []string
	for i, arg := range args {
		if arg == "--yes" {
			assumeYes = true
			continue
		}
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdio.Out, restoreUsage)
			return nil
		}
		if strings.HasPrefix(arg, "--") {
			fmt.Fprint(stdio.Err, restoreUsage)
			return errs.Exit(2)
		}
		rest = args[i:]
		break
	}
	if len(rest) > 1 {
		fmt.Fprint(stdio.Err, restoreUsage)
		return errs.Exit(2)
	}
	if !isRoot() {
		return errs.ExitMessage("ERROR: backupctl config restore must be run as root; use sudo backupctl config restore.")
	}
	archive := ""
	if len(rest) == 1 {
		archive = rest[0]
	} else {
		root, err := getwd()
		if err != nil {
			return errs.FromOS(err)
		}
		archive = filepath.Join(root, gitArchiveRelative)
	}

	if err := requireAge(); err != nil {
		return err
	}
	if !regularNoSymlink(archive) {
		fmt.Fprintf(stdio.Err, "ERROR: encrypted archive is not a regular non-symlink file: %s\n", archive)
		return errs.Exit(2)
	}
	if !assumeYes && !isTerminal(stdin) {
		fmt.Fprintln(stdio.Err, "ERROR: non-interactive restore requires --yes.")
		return errs.Exit(2)
	}
	if !assumeYes {
		answer, err := prompt("Decrypt this archive and overwrite /etc/homelab-backup configs? [y/N]: ")
		if err != nil {
			return err
		}
		if answer != "y" && answer != "Y" {
			fmt.Fprintln(stdio.Out, "Cancelled.")
			return nil
		}
	}

	if err := requireRuntimeTmpfs(runtimeDir); err != nil {
		return err
	}
	s := &session{}
	defer s.cleanup()
	var err error
	if s.work, err = privateDir("homelab-backup-restore."); err != nil {
		return err
	}
	encrypted := filepath.Join(s.work, "configs.zip.age")
	if err := CopyUntrusted(archive, encrypted, archiveLimit); err != nil {
		return err
	}
	plain := filepath.Join(s.work, "configs.zip")
	status, err := decryptWithPastedIdentity("SSH private key", encrypted, plain)
	if err != nil {
		return err
	}
	if status != 0 {
		fmt.Fprintln(stdio.Err, "ERROR: decryption failed; no system config was changed.")
		return errs.Exit(status)
	}

	// Boundary: accept exactly the three recovery files and extract each
	// known member explicitly. Extra paths, traversal entries and damaged
	// ZIPs fail before anything under the live configuration changes.
	extracted := filepath.Join(s.work, "extracted")
	if err := ExtractArchive(plain, extracted); err != nil {
		return err
	}
	if err := PreflightBundle(extracted); err != nil {
		return err
	}
	newLock, err := configLockPath(filepath.Join(extracted, "configs", "config.yaml"))
	if err != nil {
		return err
	}
	live := filepath.Join(configDir, "config.yaml")
	currentLock := defaultLockFile
	if regularNoSymlink(live) {
		lock, err := configLockPath(live)
		if errs.Is(err, errs.KeyboardInterrupt) {
			return err
		}
		if err != nil {
			reportError(err)
			fmt.Fprintln(stdio.Err, "WARNING: live config is invalid; using the default global lock for recovery.")
		} else {
			currentLock = lock
		}
	}
	for _, path := range sortedUnique(currentLock, newLock) {
		lock, err := acquireLock(path)
		if err != nil {
			return err
		}
		defer lock.release()
	}
	if regularNoSymlink(live) {
		confirmed, err := configLockPath(live)
		if errs.Is(err, errs.KeyboardInterrupt) {
			return err
		}
		if err != nil {
			confirmed = ""
		}
		if confirmed != currentLock && !(confirmed == "" && currentLock == defaultLockFile) {
			return die("live config changed while acquiring its global operation lock")
		}
	}
	if err := PublishBundle(extracted, configDir, BundleOptions{OwnerUID: bundleOwner[0], OwnerGID: bundleOwner[1]}); err != nil {
		return err
	}
	fmt.Fprintln(stdio.Out, "Restored encrypted recovery configuration into /etc/homelab-backup.")
	return nil
}

// reportError prints what the separate config-ops process printed for a
// failure that restore tolerates (the live config is only used to find the
// lock).
func reportError(err error) {
	if exit, ok := err.(*errs.ExitError); ok {
		if exit.Message != "" {
			fmt.Fprintln(stdio.Err, exit.Message)
		}
		return
	}
	fmt.Fprintf(stdio.Err, "ERROR: %v\n", err)
}
