// Package configops replaces homelab_backup/config_ops.py, the helper that
// backup-configs.sh and restore-configs.sh call (through
// config-ops-runtime.sh) to read the lock path from config.yaml, validate a
// lock file, preflight a restored config bundle, and publish an encrypted
// archive or a config bundle with rollback.
//
// Main takes the same argument list as "python -m homelab_backup.config_ops",
// plus the commands in archive.go that replace the inline python3 snippets
// the scripts used to run (bounded copies, archive removal, and creating,
// validating and extracting the config ZIP).
//
// Allowed internal imports: config, errs, stdio.
package configops
