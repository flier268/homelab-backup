// Package homelabbackup holds the files that `backupctl install` writes,
// embedded in the binary so that one downloaded file is a complete
// installer: the systemd units, the volume helper Dockerfile, the example
// config.yaml, and the web UI that "backupctl web serve" serves.
//
// It lives at the repository root because go:embed cannot reach outside a
// package's directory. internal/install and internal/web import it.
package homelabbackup

import "embed"

// Files holds systemd/*, Dockerfile.volume-rsync and config.yaml.example
// under their repository paths.
//
//go:embed systemd/*.service systemd/*.timer Dockerfile.volume-rsync config.yaml.example
var Files embed.FS

// WebUI holds webui/: the committed placeholder page and, when the web app
// was built (pnpm run build in web/ copies it there), webui/dist.
// internal/web serves webui/dist when it exists and the placeholder
// otherwise; scripts/go-test.sh build fails without webui/dist when
// HOMELAB_REQUIRE_WEBUI=1 (release builds).
//
//go:embed all:webui
var WebUI embed.FS
