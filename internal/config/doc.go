// Package config replaces homelab_backup/config.py and load_yaml from
// homelab_backup/common.py.
//
// Global config load and validation (Cfg, LockFile), including the retired
// fields alert.renotify_after and trusted_data_roots and the
// HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE override, and the YAML loader
// shared with package manifest (LoadYAML, ParseYAML).
//
// YAML library: go.yaml.in/yaml/v4, the YAML organisation's maintained
// continuation of the archived go-yaml/yaml. Documents are walked as nodes
// so PyYAML's YAML 1.1 booleans, last-wins duplicate keys and merge order
// hold; see ParseYAML.
//
// Python's die() becomes errs.Die: the ERROR line is printed and the
// returned error is a SystemExit(1).
//
// Allowed internal imports: errs, schedule, security, stdio, types.
package config
