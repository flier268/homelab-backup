// Package web is "backupctl web": the HTTP server of the web UI and its
// administrator password.
//
//   - command.go: "web serve", "web passwd", "web url" and the hidden
//     "web task-exec ID" the task executors start.
//   - settings.go: /etc/homelab-backup-web/web.yaml (listen address,
//     session timeouts, remote access and TLS). The directory is separate
//     from /etc/homelab-backup because "config import" replaces that one.
//   - tlsreload.go, selfsigned.go: the TLS certificate, reloaded when its
//     files change, and the self-signed one used while there is none.
//   - server.go, middleware.go: the handler, security headers, Host and
//     Origin checks, body limits, sessions and CSRF.
//   - api_session.go: sign-in, sign-out and the session endpoints.
//   - api_mfa.go: the authenticator app (TOTP) second step and passkey
//     sign-in, and their setup in Settings.
//   - static.go: the embedded web app (webui/dist, or the placeholder).
//   - status.go: GET /api/dashboard, built in process from the pure
//     functions "status" uses (manifests, state, due, staleness, lock
//     holder) plus one "systemctl show" for the units.
//   - api_tasks.go, api_timers.go, audit.go: tasks (package tasks runs
//     them), enabling and disabling the timers, and the audit log in
//     /var/lib/homelab-backup/web/audit.log.
//   - compose.go: GET /api/compose, what the service editor suggests from a
//     service's Compose files (parsed without running Docker).
//   - permissions.go: the chown and chmod commands suggested for a service's
//     control files and directories.
//   - restores.go: GET /api/restores and the review of a restore's
//     _meta/backup.yaml before "restore install-manifest" installs it.
//   - snapshots.go: GET /api/snapshots, "restic snapshots --no-lock" (no
//     global lock, so it works during a backup; one run at a time, 60s).
//
// Rules: handlers never write to stdio (requests run concurrently; they log
// through the server's logger) and never call cli.HandleInterrupt's
// machinery: "web serve" handles SIGINT and SIGTERM itself and shuts down
// gracefully.
//
// The administrator password is effectively root: it allows editing
// backup.yaml hooks, which run as root. Hence loopback by default, TLS for
// remote access, throttled sign-in and a password re-check for destructive
// actions.
//
// Allowed internal imports: alerting, backup, backupstate, config, errs, lock, manifest, restic, restore, runner, schedule, security, shlex, stdio, treelist, types, units, version, web/auth, web/tasks.
package web
