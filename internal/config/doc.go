// Package config will replace homelab_backup/config.py, load_yaml from
// homelab_backup/common.py (proposed), GlobalConfig from
// homelab_backup/types.py (unless a types package is added).
//
// Global config load and validation, including the retired-field shims
// alert.renotify_after and trusted_data_roots.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, runner, schedule, security, shlex, stdio.
package config
