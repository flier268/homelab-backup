// Package launcher replaces the Python launcher script that install.sh
// used to put at /usr/local/sbin/backupctl.
//
// The installed layout is
//
//	/usr/local/lib/homelab-backup/releases/release.XXXXXX/
//	    backupctl                 this binary
//	    .lease                    shared flock while a process uses the release
//	    volume-helper-image       {"tag":"homelab/volume-rsync:release.XXXXXX","image_id":"sha256:..."}
//	    Dockerfile.volume-rsync   to rebuild a pruned helper image
//	    GUIDE.html                for backupctl docs
//	/usr/local/lib/homelab-backup/current -> releases/release.XXXXXX
//	/usr/local/sbin/backupctl -> /usr/local/lib/homelab-backup/releases/release.XXXXXX/backupctl
//
// Prepare runs before anything else. When the running executable is the
// backupctl of a release directory it pins that release (the one the
// executable belongs to, never whatever current points to by then): it
// takes a shared flock on .lease for the life of the process, so install.sh
// and uninstall.sh see the release as in use, and sets the
// HOMELAB_BACKUP_RELEASE_* variables the rest of the program reads. Any
// other executable (dist/ in a checkout, go run, the parity harness) is a
// development run and the environment is left alone.
//
// Allowed internal imports: none.
package launcher
