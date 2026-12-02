// Package docs opens the installed GUIDE.html in a browser. DocsFailed is
// errs.NewKind("DocsError", errs.Failed). docs.go validates the
// release layout and the guide file; xdg.go opens the guide with xdg-open.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package docs
