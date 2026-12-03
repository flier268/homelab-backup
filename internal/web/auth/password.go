package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

// Iterations is the PBKDF2-SHA256 work factor of new hashes (OWASP 2023).
const Iterations = 600_000

// MinPasswordLength is the shortest administrator password accepted.
const MinPasswordLength = 12

const (
	hashScheme = "pbkdf2-sha256"
	saltLen    = 16
	keyLen     = 32
)

// HashPassword returns the stored form of password:
// "pbkdf2-sha256$ITERATIONS$SALT$KEY" with base64 (raw, std) salt and key.
func HashPassword(password string) (string, error) {
	if len([]rune(password)) < MinPasswordLength {
		return "", errs.Invalidf("the password must have at least %d characters", MinPasswordLength)
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", errs.FromOS(err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, Iterations, keyLen)
	if err != nil {
		return "", errs.Failedf("pbkdf2: %v", err)
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, Iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// VerifyPassword reports whether password matches the stored hash. A
// malformed hash is an error, never a match.
func VerifyPassword(stored, password string) (bool, error) {
	parts := strings.Split(strings.TrimSpace(stored), "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return false, errs.Invalidf("unsupported password hash format")
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 100_000 || iterations > 10_000_000 {
		return false, errs.Invalidf("invalid password hash iteration count")
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[2])
	want, err2 := enc.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(salt) < 8 || len(want) != keyLen {
		return false, errs.Invalidf("invalid password hash encoding")
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return false, errs.Failedf("pbkdf2: %v", err)
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// PasswordFile is the stored hash of the administrator password.
type PasswordFile struct{ Path string }

// Identity identifies one version of the password file. Write publishes a
// new file (a new inode), so a changed password changes the identity.
type Identity struct {
	Dev, Ino uint64
	Mtime    int64
	Size     int64
}

// Read returns the stored hash and the file's identity. The file must be
// a protected, private (0600) regular file.
func (p PasswordFile) Read() (string, Identity, error) {
	identity, err := p.Identity()
	if err != nil {
		return "", Identity{}, err
	}
	text, err := security.ReadControlText(p.Path, security.ControlFileOptions{Private: true})
	if err != nil {
		return "", Identity{}, err
	}
	return strings.TrimSpace(text), identity, nil
}

// Identity returns the current identity of the file (lstat, not followed).
func (p PasswordFile) Identity() (Identity, error) {
	var st unix.Stat_t
	if err := unix.Lstat(p.Path, &st); err != nil {
		return Identity{}, errs.FromOS(&os.PathError{Op: "lstat", Path: p.Path, Err: err})
	}
	return Identity{Dev: uint64(st.Dev), Ino: uint64(st.Ino), Mtime: st.Mtim.Nano(), Size: st.Size}, nil
}

// Exists reports whether a password has been set.
func (p PasswordFile) Exists() bool {
	_, err := p.Identity()
	return err == nil
}

// Write stores the hash of password atomically as a 0600 file.
func (p PasswordFile) Write(password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return security.AtomicWriteFile(p.Path, []byte(hash+"\n"))
}
