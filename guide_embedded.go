//go:build embedguide

package homelabbackup

import _ "embed"

// Guide is the offline GUIDE.html built from docs/.
//
//go:embed GUIDE.html
var Guide []byte
