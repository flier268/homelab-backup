// Package alerting replaces homelab_backup/alerting.py: optional, stateless
// healthchecks pings.
//
// The ping URL is a secret, so it is read from the private control file
// named by alert.notify_url_file and never printed. Notify sends one POST
// (a success ping, or a /fail ping with a text body); delivery problems are
// WARNING lines on stderr, never errors.
//
// Allowed internal imports: errs, security, stdio, types.
package alerting
