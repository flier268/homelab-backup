// Package launcher pins the release a backupctl process runs from, so that
// install and uninstall see it as in use. /usr/local/sbin/backupctl is a
// symlink to the current release's binary.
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
// takes a shared flock on .lease for the life of the process, so install
// and uninstall (and the shell scripts of 1.1.0 and earlier) see the
// release as in use, and sets the HOMELAB_BACKUP_RELEASE_* variables the
// rest of the program reads. Any
// other executable (dist/ in a checkout, go run, the parity harness) is a
// development run and the environment is left alone.
//
// Allowed internal imports: none.
package launcher
