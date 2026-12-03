// Package homelabbackup holds the files that `backupctl install` writes,
// embedded in the binary so that one downloaded file is a complete
// installer: the systemd units, the volume helper Dockerfile, the example
// config.yaml and, in release builds, the offline GUIDE.html.
//
// It lives at the repository root because go:embed cannot reach outside a
// package's directory. internal/install and internal/web import it.
//
// GUIDE.html is a build product of docs/ (pnpm run build writes it to the
// repository root). It is embedded only when the binary is built with
// -tags embedguide (guide_embedded.go); scripts/go-test.sh build adds the
// tag when GUIDE.html exists and fails when HOMELAB_REQUIRE_GUIDE=1 and it
// does not. Other builds have Guide == nil (guide_absent.go) and the
// installer says so.
package homelabbackup

import "embed"

// Files holds systemd/*, Dockerfile.volume-rsync and config.yaml.example
// under their repository paths.
//
//go:embed systemd/*.service systemd/*.timer Dockerfile.volume-rsync config.yaml.example
var Files embed.FS

// WebUI holds webui/: the committed placeholder page and, when the web app
// was built (pnpm run build in docs/), webui/dist. internal/web serves
// webui/dist when it exists and the placeholder otherwise.
//
//go:embed all:webui
var WebUI embed.FS
