package auth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"

	"github.com/flier268/homelab-backup/internal/errs"
)

// WebAuthn (passkeys) with "none" attestation. The browser hands over the
// public key as SPKI (AuthenticatorAttestationResponse.getPublicKey) and
// the authenticator data as bytes (getAuthenticatorData), so no CBOR or
// COSE decoding is needed. Registration happens inside an authenticated
// session, after the administrator password: the authenticator's make is
// not checked.

// COSE algorithm identifiers offered at registration.
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// PasskeyAlgorithms are offered in this order of preference.
var PasskeyAlgorithms = []int{AlgES256, AlgEdDSA, AlgRS256}

const (
	flagUserPresent  = 0x01
	flagUserVerified = 0x04
	flagAttested     = 0x40
)

// AuthData is the part of the authenticator data the server checks.
type AuthData struct {
	RPIDHash     [32]byte
	Flags        byte
	SignCount    uint32
	CredentialID []byte
}

// ParseAuthData decodes authenticator data (WebAuthn §6.1): the RP ID
// hash, flags, signature counter and, when attested, the credential ID.
func ParseAuthData(b []byte) (AuthData, error) {
	var d AuthData
	if len(b) < 37 {
		return d, errs.Invalidf("authenticator data too short")
	}
	copy(d.RPIDHash[:], b[:32])
	d.Flags = b[32]
	d.SignCount = binary.BigEndian.Uint32(b[33:37])
	if d.Flags&flagAttested != 0 {
		// AAGUID (16 bytes), credential ID length (2), credential ID.
		if len(b) < 37+18 {
			return d, errs.Invalidf("attested credential data too short")
		}
		n := int(binary.BigEndian.Uint16(b[53:55]))
		if n == 0 || n > 1023 || len(b) < 55+n {
			return d, errs.Invalidf("invalid credential ID length")
		}
		d.CredentialID = b[55 : 55+n]
	}
	return d, nil
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

// checkClientData verifies the ceremony type, the server's challenge
// (base64url, as the browser encodes it) and the origin.
func checkClientData(raw []byte, typ, challenge, origin string) error {
	var c clientData
	if err := json.Unmarshal(raw, &c); err != nil {
		return errs.Invalidf("invalid client data")
	}
	switch {
	case c.Type != typ:
		return errs.Invalidf("unexpected ceremony %q", c.Type)
	case subtle.ConstantTimeCompare([]byte(c.Challenge), []byte(challenge)) != 1:
		return errs.Invalidf("challenge mismatch")
	case c.Origin != origin:
		return errs.Invalidf("origin %q does not match %q", c.Origin, origin)
	case c.CrossOrigin:
		return errs.Invalidf("cross-origin use refused")
	}
	return nil
}

func checkAuthData(d AuthData, rpID string) error {
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(d.RPIDHash[:], want[:]) != 1 {
		return errs.Invalidf("the passkey belongs to another site")
	}
	if d.Flags&flagUserPresent == 0 || d.Flags&flagUserVerified == 0 {
		return errs.Invalidf("the authenticator did not verify the user (PIN or biometrics)")
	}
	return nil
}

// parsePublicKey checks that spki holds a key of algorithm alg.
func parsePublicKey(spki []byte, alg int) (crypto.PublicKey, error) {
	key, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, errs.Invalidf("invalid public key")
	}
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if alg == AlgES256 && k.Curve == elliptic.P256() {
			return k, nil
		}
	case ed25519.PublicKey:
		if alg == AlgEdDSA {
			return k, nil
		}
	case *rsa.PublicKey:
		if alg == AlgRS256 && k.N.BitLen() >= 2048 {
			return k, nil
		}
	}
	return nil, errs.Invalidf("unsupported key type for algorithm %d", alg)
}

// Registration is a verified new passkey.
type Registration struct {
	CredentialID []byte
	SignCount    uint32
}

// VerifyRegistration checks a navigator.credentials.create() response for
// rpID and origin against the issued challenge.
func VerifyRegistration(rpID, origin, challenge string, clientDataJSON, authData, spki []byte, alg int) (Registration, error) {
	if err := checkClientData(clientDataJSON, "webauthn.create", challenge, origin); err != nil {
		return Registration{}, err
	}
	d, err := ParseAuthData(authData)
	if err != nil {
		return Registration{}, err
	}
	if err := checkAuthData(d, rpID); err != nil {
		return Registration{}, err
	}
	if d.CredentialID == nil {
		return Registration{}, errs.Invalidf("no credential in the authenticator data")
	}
	if _, err := parsePublicKey(spki, alg); err != nil {
		return Registration{}, err
	}
	return Registration{CredentialID: bytes.Clone(d.CredentialID), SignCount: d.SignCount}, nil
}

// VerifyAssertion checks a navigator.credentials.get() response for the
// stored passkey p and returns the new signature counter. A counter that
// does not grow (when the authenticator keeps one) means a cloned
// authenticator and is refused.
func VerifyAssertion(p Passkey, origin, challenge string, clientDataJSON, authData, signature []byte) (uint32, error) {
	if err := checkClientData(clientDataJSON, "webauthn.get", challenge, origin); err != nil {
		return 0, err
	}
	d, err := ParseAuthData(authData)
	if err != nil {
		return 0, err
	}
	if err := checkAuthData(d, p.RPID); err != nil {
		return 0, err
	}
	spki, err := base64.StdEncoding.DecodeString(p.PublicKey)
	if err != nil {
		return 0, errs.Invalidf("stored public key is invalid")
	}
	key, err := parsePublicKey(spki, p.Algorithm)
	if err != nil {
		return 0, err
	}
	clientHash := sha256.Sum256(clientDataJSON)
	signed := append(bytes.Clone(authData), clientHash[:]...)
	digest := sha256.Sum256(signed)
	ok := false
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		ok = ecdsa.VerifyASN1(k, digest[:], signature)
	case ed25519.PublicKey:
		ok = ed25519.Verify(k, signed, signature)
	case *rsa.PublicKey:
		ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], signature) == nil
	}
	if !ok {
		return 0, errs.Invalidf("invalid signature")
	}
	if (d.SignCount != 0 || p.SignCount != 0) && d.SignCount <= p.SignCount {
		return 0, errs.Invalidf("the signature counter went backwards (a cloned authenticator?)")
	}
	return d.SignCount, nil
}
