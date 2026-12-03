// Package web is "backupctl web": the HTTP server of the web UI and its
// administrator password.
//
//   - command.go: "web serve", "web passwd" and "web url".
//   - settings.go: /etc/homelab-backup-web/web.yaml (listen address,
//     session timeouts, remote access and TLS). The directory is separate
//     from /etc/homelab-backup because "config import" replaces that one.
//   - server.go, middleware.go: the handler, security headers, Host and
//     Origin checks, body limits, sessions and CSRF.
//   - api_session.go: sign-in, sign-out and the session endpoints.
//   - static.go: the embedded web app (webui/dist, or the placeholder).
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
// Allowed internal imports: config, errs, security, stdio, version, web/auth.
package web
