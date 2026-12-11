package restore

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// ManifestReview is what an operator reviews before installing a
// downloaded restore's _meta/backup.yaml as the service's local manifest.
type ManifestReview struct {
	Service string `json:"service"`
	// Content is the snapshot's _meta/backup.yaml and SHA256 its digest.
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
	// Target is where the manifest is (or would be) installed.
	Target string `json:"target"`
	// Installed: the service already has a local manifest (at Target), so
	// there is nothing to install. TargetExists: Target is taken by a file
	// that is not this service's manifest.
	Installed    bool `json:"installed"`
	TargetExists bool `json:"target_exists"`
	// Problem says why the manifest cannot be installed ("" when it can).
	Problem string `json:"problem"`
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSHA256 reports whether value is a lowercase hexadecimal SHA-256.
func ValidSHA256(value string) bool { return sha256RE.MatchString(value) }

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// readRestoredManifest returns the text of the restore's _meta/backup.yaml.
func readRestoredManifest(root string) (string, error) {
	source := restoredManifestPath(root)
	text, err := security.ReadControlText(source, security.ControlFileOptions{AllowUnprotected: true})
	if errs.Is(err, errs.NotFound) {
		return "", errs.Errorf(errs.Failed, "restored snapshot does not contain %s; cannot reconstruct backup manifest: %w", source, err)
	}
	return text, err
}

// ReviewRestoredManifest reads, without changing anything, the
// _meta/backup.yaml of the downloaded restore restoreDir
// (restore_root/SERVICE/RESTORE_ID) and where it would be installed.
func ReviewRestoredManifest(c types.GlobalConfig, service, restoreDir string) (ManifestReview, error) {
	root, err := validatedApplyWorkspace(c, service, restoreDir)
	if err != nil {
		return ManifestReview{}, err
	}
	text, err := readRestoredManifest(root)
	if err != nil {
		return ManifestReview{}, err
	}
	review := ManifestReview{Service: service, Content: text, SHA256: digest(text)}
	local, serviceDir, relativeDir, err := restoredManifestLocation(c, service, root)
	if err != nil {
		return ManifestReview{}, err
	}
	review.Target = joinPath(serviceDir, "backup.yaml")
	switch {
	case local != nil:
		review.Installed = true
		review.Problem = "the service already has a local manifest"
	case lexists(review.Target):
		review.TargetExists = true
		review.Problem = review.Target + " already exists"
	default:
		if _, err := parseRestoredManifest(text, restoredManifestPath(root), service, serviceDir, relativeDir); err != nil {
			review.Problem = err.Error()
		}
	}
	return review, nil
}

// InstallManifestArgs are the arguments of "restore install-manifest".
type InstallManifestArgs struct {
	Service, RestoreDir string
	// SHA256 is the digest of the reviewed manifest ("": not checked).
	SHA256 string
	Yes    bool
}

// CmdInstallManifest installs the reviewed _meta/backup.yaml of a
// downloaded restore as the protected local manifest of a service that has
// none (a fresh rebuild). It never replaces an existing file; "restore
// apply" then uses the installed manifest.
func CmdInstallManifest(c types.GlobalConfig, args InstallManifestArgs) error {
	if !args.Yes {
		return errs.Die("restore install-manifest requires --yes")
	}
	expected := strings.ToLower(args.SHA256)
	if expected != "" && !ValidSHA256(expected) {
		return errs.Die("--sha256 must be a 64 character hexadecimal SHA-256")
	}
	l, err := acquire(c)
	if err != nil {
		return err
	}
	defer l.Release()
	root, err := validatedApplyWorkspaceFn(c, args.Service, args.RestoreDir)
	if err != nil {
		return err
	}
	local, serviceDir, relativeDir, err := restoredManifestLocation(c, args.Service, root)
	if err != nil {
		return err
	}
	if local != nil {
		return errs.Die(fmt.Sprintf("%s already has a local manifest: %s; edit it instead, or run backupctl restore apply",
			args.Service, str(local["_path"])))
	}
	target := joinPath(serviceDir, "backup.yaml")
	if lexists(target) {
		return errs.Die(target + " already exists; it is not replaced")
	}
	text, err := readRestoredManifest(root)
	if err != nil {
		return err
	}
	if sum := digest(text); expected != "" && sum != expected {
		return errs.Die(fmt.Sprintf("%s changed since it was reviewed (sha256 %s, reviewed %s); review it again",
			restoredManifestPath(root), sum, expected))
	}
	if _, err := parseRestoredManifest(text, restoredManifestPath(root), args.Service, serviceDir, relativeDir); err != nil {
		return err
	}
	if _, err := security.EnsureControlDirectory(serviceDir); err != nil {
		return err
	}
	if err := security.AtomicCreateFile(target, []byte(text)); err != nil {
		return err
	}
	installed, err := manifest.FindManifest(c, args.Service, true)
	if err != nil {
		return err
	}
	if installed == nil || str(installed["_path"]) != target {
		return errs.Failedf("installed %s, but it is not the manifest found for %s; check services_root", target, args.Service)
	}
	fmt.Fprintf(stdio.Out, "Installed manifest for %s: %s\n", manifest.ServiceLabel(installed), target)
	fmt.Fprintf(stdio.Out, "Next: backupctl validate, then backupctl restore apply %s %s --yes\n", args.Service, root)
	return nil
}
