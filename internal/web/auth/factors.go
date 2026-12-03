package auth

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

// TOTPFactor is the authenticator app second step.
type TOTPFactor struct {
	Secret string `json:"secret"`
	// LastStep is the time step of the last accepted code.
	LastStep int64     `json:"last_step"`
	Enabled  time.Time `json:"enabled"`
}

// Passkey is one registered WebAuthn credential.
type Passkey struct {
	// ID is the credential ID, base64url without padding.
	ID   string `json:"id"`
	Name string `json:"name"`
	// RPID is the host name the passkey was created for.
	RPID string `json:"rp_id"`
	// PublicKey is the SPKI DER in standard base64.
	PublicKey string     `json:"public_key"`
	Algorithm int        `json:"algorithm"`
	SignCount uint32     `json:"sign_count"`
	Created   time.Time  `json:"created"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
}

// Factors are the administrator's sign-in factors besides the password.
type Factors struct {
	TOTP     *TOTPFactor `json:"totp,omitempty"`
	Passkeys []Passkey   `json:"passkeys"`
	// UserID is the stable random WebAuthn user handle.
	UserID string `json:"user_id"`
}

// Empty reports whether no factor is configured.
func (f Factors) Empty() bool { return f.TOTP == nil && len(f.Passkeys) == 0 }

// FactorsFile stores Factors as a private (0600) JSON file.
type FactorsFile struct{ Path string }

// Load returns the stored factors; a missing file is no factors.
func (f FactorsFile) Load() (Factors, error) {
	var out Factors
	if _, err := os.Lstat(f.Path); os.IsNotExist(err) {
		return out, nil
	}
	text, err := security.ReadControlText(f.Path, security.ControlFileOptions{Private: true})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return Factors{}, errs.Invalidf("%s: invalid JSON: %v", f.Path, err)
	}
	return out, nil
}

// Save writes factors atomically (0600). With no factors left the file
// is removed.
func (f FactorsFile) Save(factors Factors) error {
	if factors.Empty() {
		if err := os.Remove(f.Path); err != nil && !os.IsNotExist(err) {
			return errs.FromOS(err)
		}
		return nil
	}
	if factors.UserID == "" {
		id, err := NewUserID()
		if err != nil {
			return err
		}
		factors.UserID = id
	}
	data, err := json.MarshalIndent(factors, "", "  ")
	if err != nil {
		return errs.Failedf("encode factors: %v", err)
	}
	return security.AtomicWriteFile(f.Path, append(data, '\n'))
}

// NewUserID returns a random WebAuthn user handle (base64url).
func NewUserID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", errs.FromOS(err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
