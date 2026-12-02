// Package types replaces homelab_backup/types.py.
//
// GlobalConfig, ServiceManifest and BackupState mirror the Python dicts as
// named maps. Validation inspects raw YAML values, unknown keys, retired
// keys and private entries such as "_path" and "_dir", and its error
// messages are part of the contract, so these are not structs during the
// port (see docs/go-port/PLAN.md).
//
// Allowed internal imports: none.
package types

// GlobalConfig is the loaded /etc/homelab-backup/config.yaml mapping.
type GlobalConfig map[string]any

// ServiceManifest is one loaded backup.yaml mapping, including the private
// "_path", "_dir" and "_relative_dir" entries added by discovery.
type ServiceManifest map[string]any

// BackupState is one per-service state JSON mapping.
type BackupState map[string]any
