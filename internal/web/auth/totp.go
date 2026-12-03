package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// TOTP (RFC 6238) as every authenticator app implements it: HMAC-SHA1,
// 6 digits, 30-second steps.
const (
	TOTPDigits = 6
	TOTPPeriod = 30
	// totpSecretLen is 160 bits, the HMAC-SHA1 block RFC 4226 recommends.
	totpSecretLen = 20
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a random secret in unpadded base32 (what apps
// accept when typed in).
func NewTOTPSecret() (string, error) {
	b := make([]byte, totpSecretLen)
	if _, err := rand.Read(b); err != nil {
		return "", errs.FromOS(err)
	}
	return base32NoPad.EncodeToString(b), nil
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	key, err := base32NoPad.DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil || len(key) == 0 {
		return nil, errs.Invalidf("invalid TOTP secret")
	}
	return key, nil
}

// hotp is RFC 4226 for one counter value.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%mod)
}

// TOTPCode is the code an authenticator app shows for secret at t.
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, uint64(TOTPStep(t)), TOTPDigits), nil
}

// TOTPStep is the time step of t.
func TOTPStep(t time.Time) int64 { return t.Unix() / TOTPPeriod }

// VerifyTOTP checks code against secret at now, allowing one step of clock
// drift either way. Steps at or before last (the step of the previous
// accepted code) are refused, so a code works once. It returns the step
// that matched.
func VerifyTOTP(secret, code string, now time.Time, last int64) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != TOTPDigits || strings.Trim(code, "0123456789") != "" {
		return 0, false
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}
	current := TOTPStep(now)
	matched, found := int64(0), 0
	for step := current - 1; step <= current+1; step++ {
		// Compare every candidate so the time taken does not depend on
		// which one matched.
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(step), TOTPDigits)), []byte(code)) == 1 && step > last && found == 0 {
			matched, found = step, 1
		}
	}
	return matched, found == 1
}

// TOTPURI is the otpauth:// link the QR code carries.
func TOTPURI(secret, issuer, account string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(TOTPDigits))
	q.Set("period", fmt.Sprint(TOTPPeriod))
	return "otpauth://totp/" + label + "?" + q.Encode()
}
