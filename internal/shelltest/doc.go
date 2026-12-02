// Package shelltest holds the tests of the parts of the repository that are
// not Go code: the shell that remains (the install.sh shim that 1.1.0's
// upgrader runs, and scripts/*.sh), the systemd units, the helper
// Dockerfile, the CI workflow, .gitignore/.gitattributes and the
// documentation app's repository contract. They replace
// tests/test_shell_scripts.py, tests/test_systemd_units.py, the Dockerfile
// part of tests/test_helper_image.py and tests/test_docs_contract.py.
//
// Most cases are text and structure assertions on the files themselves; the
// shim cases run install.sh in bash against a fake binary, and
// TestBuiltBinarySupportsHelpAndVersion runs a binary built once per test
// run from ./cmd/backupctl (or HOMELAB_BACKUP_TEST_BINARY) in a temporary
// directory, so the source tree is never written. The cases of the retired
// install.sh, uninstall.sh, backup-configs.sh, restore-configs.sh and
// config-ops-runtime.sh moved to internal/install and internal/configops
// with the code they tested.
//
// Cases that need a tool scripts/go-test.sh may lack skip explicitly.
//
// The package has no non-test code. The tests use package config only to
// load YAML with backupctl's own loader.
//
// Allowed internal imports: config.
package shelltest
