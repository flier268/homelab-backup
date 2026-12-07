// Package alerting sends optional, stateless healthchecks pings and
// webhook event notifications.
//
// The ping URL is a secret, so it is read from the private control file
// named by alert.notify_url_file and never printed. Notify sends one POST
// (a success ping, or a /fail ping with a text body); delivery problems are
// WARNING lines on stderr, never errors.
//
// alert.webhooks lists any number of webhooks (Discord, Slack-compatible,
// Microsoft Teams Workflows, Telegram, ntfy, Gotify or generic JSON), each
// with its URL in its own private url_file, a min_level and an optional
// list of events. Emit sends one Event to every webhook that wants it,
// concurrently; with no webhook configured it does nothing and prints
// nothing. Like Notify it never returns an error.
//
// Allowed internal imports: errs, security, stdio, types.
package alerting
