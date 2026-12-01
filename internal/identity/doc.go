// Package identity replaces homelab_backup/identity.py.
//
// Account lookup and subprocess identity (uid, gid, supplementary groups)
// for manifest actions, plus the fixed action environment.
//
// Name resolution: Python resolves user names with pwd.getpwnam, which goes
// through NSS (files, LDAP, SSSD, systemd-homed, ...). The Go binary is
// static (CGO_ENABLED=0), so os/user reads /etc/passwd only. A user that
// exists only in a network or homed database is "local user does not exist"
// here. The numeric "UID:GID" form never consults a user database and works
// everywhere. See docs/go-port/NOTES.md.
//
// Allowed internal imports: errs.
package identity
