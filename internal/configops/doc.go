// Package configops implements "backupctl config export" and "backupctl
// config import": the age-encrypted disaster-recovery archive of
// restic-password and config.yaml, plus rclone.conf and repository.env when
// they exist.
//
//   - command.go, backup.go, restore.go: the two commands, with their
//     prompts, checks and exit codes (2 for usage, 75 for an
//     archive publication in an uncertain state, age's status for a failed
//     decryption, 130 for an interrupt). Plaintext exists only in private
//     0700 work directories on tmpfs below /run, removed on every exit.
//   - terminal.go, age.go: prompts read one byte at a time (the pasted
//     private key that follows is read by age from the same descriptor),
//     echo off while a key is pasted, and age run as a child.
//   - archive.go: the config ZIP (member whitelist, 16 MiB member limit,
//     CRC check) and bounded copies.
//   - preflight.go, publish.go: lock paths, bundle preflight, and the
//     archive and bundle publications with their fsync and rollback
//     sequences.
//   - main.go: the hidden "backupctl config-ops" commands, the steps that
//     run as the output user in a separate process (runuser), so root
//     never opens a pathname the user chose.
//
// Allowed internal imports: config, errs, lock, restic, runner, security, stdio.
package configops
