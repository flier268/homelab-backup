// Package shelltest holds the tests of the parts of the repository that are
// not Go code: the shell scripts (install.sh, uninstall.sh,
// backup-configs.sh, restore-configs.sh, config-ops-runtime.sh and
// scripts/*.sh), the systemd units, the helper Dockerfile, the CI workflow,
// .gitignore/.gitattributes and the documentation app's repository
// contract. They replace tests/test_shell_scripts.py,
// tests/test_systemd_units.py, the Dockerfile part of
// tests/test_helper_image.py and tests/test_docs_contract.py.
//
// Two kinds of test live here:
//
//   - text and structure assertions on the files themselves;
//   - behavioural tests that source a config script in bash and call one of
//     its functions, as the Python tests did. Those scripts run the hidden
//     "backupctl config-ops" helper of a binary built once per test run
//     from ./cmd/backupctl (or HOMELAB_BACKUP_TEST_BINARY) and placed in a
//     temporary copy of the scripts, so the source tree is never written.
//     When a release is installed under /usr/local/lib/homelab-backup the
//     scripts use that release instead, exactly as in production.
//
// Cases that need root, runuser, age or ssh-keygen skip explicitly when
// those are unavailable. scripts/go-test.sh provides age, ssh-keygen, git,
// flock, runuser and systemd-analyze but runs unprivileged; the root cases
// run in the VM (vm-guest-e2e.sh gounit).
//
// The package has no non-test code. The tests use package config only to
// load YAML with backupctl's own loader.
//
// Allowed internal imports: config.
package shelltest
