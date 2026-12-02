//go:build !embedguide

package homelabbackup

// Guide is nil: this binary was built without -tags embedguide, so it
// carries no GUIDE.html (see assets.go).
var Guide []byte
