// Package identity resolves and validates the identity manifest actions run
// as.
//
// Account lookup and subprocess identity (uid, gid, supplementary groups)
// for manifest actions, plus the fixed action environment.
//
// Name resolution: releases up to 1.0.x resolved user names through NSS
// (files, LDAP, SSSD, systemd-homed, ...). This binary is static
// (CGO_ENABLED=0), so os/user reads /etc/passwd only. A user that exists
// only in a network or homed database is "local user does not exist"
// here. The numeric "UID:GID" form never consults a user database and
// works everywhere. See docs/go-port/NOTES.md.
//
// Allowed internal imports: errs.
package identity
