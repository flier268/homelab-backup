// Package docs replaces homelab_backup/docs.py.
//
// Open the installed GUIDE.html in a browser. DocsError is
// errs.NewKind("DocsError", errs.RuntimeError). docs.go ports the release
// layout and file validation; browser.go stands in for Python's
// webbrowser.open, which has no Go equivalent.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package docs
