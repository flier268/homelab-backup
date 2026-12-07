// Package config loads and validates the global configuration and holds the
// YAML loader shared with package manifest.
//
// Global config load and validation (Cfg, LockFile), including the retired
// fields alert.renotify_after and trusted_data_roots and the
// HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE override, and the YAML loader
// shared with package manifest (LoadYAML, ParseYAML).
//
// YAML library: go.yaml.in/yaml/v4, the YAML organisation's maintained
// continuation of the archived go-yaml/yaml. Documents are walked as nodes
// so the YAML 1.1 booleans, last-wins duplicate keys and merge order that
// earlier releases accepted still hold; see ParseYAML.
//
// Fatal configuration problems use errs.Die: the ERROR line is printed and
// the returned error is an exit request with status 1.
//
// Allowed internal imports: alerting, errs, schedule, security, stdio, types.
package config
