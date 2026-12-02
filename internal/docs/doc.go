// Package docs replaces homelab_backup/docs.py.
//
// Open the installed GUIDE.html in a browser. DocsError is
// errs.NewKind("DocsError", errs.RuntimeError). docs.go ports the release
// layout and file validation; xdg.go opens the guide with xdg-open in place
// of Python's webbrowser.open.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package docs
