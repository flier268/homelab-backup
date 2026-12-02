// Package types defines the named map types for the global config, service
// manifests and backup state.
//
// GlobalConfig, ServiceManifest and BackupState are maps rather than
// structs. Validation inspects raw YAML values, unknown keys, retired keys
// and private entries such as "_path" and "_dir", and its error messages are
// part of the contract.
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
