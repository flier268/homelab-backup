package auth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHOTPRFC6238Vectors(t *testing.T) {
	// RFC 6238 appendix B, SHA-1, 8 digits.
	key := []byte("12345678901234567890")
	for unix, want := range map[int64]string{
		59: "94287082", 1111111109: "07081804", 1111111111: "14050471",
		1234567890: "89005924", 2000000000: "69279037", 20000000000: "65353130",
	} {
		if got := hotp(key, uint64(unix/TOTPPeriod), 8); got != want {
			t.Errorf("T=%d: got %s, want %s", unix, got, want)
		}
	}
}

func TestVerifyTOTP(t *testing.T) {
	secret := base32NoPad.EncodeToString([]byte("12345678901234567890"))
	now := time.Unix(1111111111, 0)
	key, _ := decodeTOTPSecret(secret)
	code := hotp(key, uint64(TOTPStep(now)), TOTPDigits)

	step, ok := VerifyTOTP(secret, code, now, 0)
	if !ok || step != TOTPStep(now) {
		t.Fatalf("current code refused")
	}
	if _, ok := VerifyTOTP(secret, code, now, step); ok {
		t.Error("a code was accepted twice")
	}
	if _, ok := VerifyTOTP(secret, code[:3]+" "+code[3:], now.Add(30*time.Second), 0); !ok {
		t.Error("one step of drift (and a space) refused")
	}
	if _, ok := VerifyTOTP(secret, code, now.Add(90*time.Second), 0); ok {
		t.Error("a code three steps old was accepted")
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a"} {
		if _, ok := VerifyTOTP(secret, bad, now, 0); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	uri := TOTPURI(secret, "homelab-backup", "nas 1")
	if !strings.HasPrefix(uri, "otpauth://totp/homelab-backup:nas%201?") || !strings.Contains(uri, "secret="+secret) {
		t.Errorf("uri %s", uri)
	}
	fresh, err := NewTOTPSecret()
	if err != nil || len(fresh) != 32 {
		t.Errorf("secret %q %v", fresh, err)
	}
}

func TestFactorsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factors.json")
	f := FactorsFile{Path: path}
	got, err := f.Load()
	if err != nil || !got.Empty() {
		t.Fatalf("missing file: %+v %v", got, err)
	}
	if err := f.Save(Factors{TOTP: &TOTPFactor{Secret: "ABC"}}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	got, err = f.Load()
	if err != nil || got.TOTP == nil || got.TOTP.Secret != "ABC" || got.UserID == "" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if err := f.Save(Factors{UserID: got.UserID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("empty factors should remove the file")
	}
}

// authenticator signs like a passkey would.
type authenticator struct {
	t      *testing.T
	signer crypto.Signer
	alg    int
	credID []byte
	count  uint32
	flags  byte
}

func newAuthenticator(t *testing.T, alg int) *authenticator {
	var signer crypto.Signer
	var err error
	switch alg {
	case AlgES256:
		signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case AlgEdDSA:
		_, signer, err = ed25519.GenerateKey(rand.Reader)
	case AlgRS256:
		signer, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		t.Fatal(err)
	}
	return &authenticator{t: t, signer: signer, alg: alg, credID: []byte("credential-1"), flags: flagUserPresent | flagUserVerified}
}

func (a *authenticator) spki() []byte {
	der, err := x509.MarshalPKIXPublicKey(a.signer.Public())
	if err != nil {
		a.t.Fatal(err)
	}
	return der
}

func (a *authenticator) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	flags := a.flags
	if attested {
		flags |= flagAttested
	}
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, a.count)
	if attested {
		b = append(b, make([]byte, 16)...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(a.credID)))
		b = append(b, a.credID...)
	}
	return b
}

func clientJSON(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin})
	return b
}

func (a *authenticator) sign(authData, client []byte) []byte {
	ch := sha256.Sum256(client)
	signed := append(bytes.Clone(authData), ch[:]...)
	var sig []byte
	var err error
	if a.alg == AlgEdDSA {
		sig, err = a.signer.Sign(rand.Reader, signed, crypto.Hash(0))
	} else {
		d := sha256.Sum256(signed)
		sig, err = a.signer.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	if err != nil {
		a.t.Fatal(err)
	}
	return sig
}

func TestPasskeyRegistrationAndSignIn(t *testing.T) {
	const rp, origin = "localhost", "http://localhost:8765"
	for _, alg := range PasskeyAlgorithms {
		a := newAuthenticator(t, alg)
		reg, err := VerifyRegistration(rp, origin, "c1", clientJSON("webauthn.create", "c1", origin), a.authData(rp, true), a.spki(), alg)
		if err != nil || !bytes.Equal(reg.CredentialID, a.credID) {
			t.Fatalf("alg %d: registration: %v", alg, err)
		}
		p := Passkey{RPID: rp, PublicKey: base64.StdEncoding.EncodeToString(a.spki()), Algorithm: alg}

		a.count = 5
		ad, cd := a.authData(rp, false), clientJSON("webauthn.get", "c2", origin)
		count, err := VerifyAssertion(p, origin, "c2", cd, ad, a.sign(ad, cd))
		if err != nil || count != 5 {
			t.Fatalf("alg %d: sign-in: %d %v", alg, count, err)
		}
		p.SignCount = count
		if _, err := VerifyAssertion(p, origin, "c2", cd, ad, a.sign(ad, cd)); err == nil {
			t.Errorf("alg %d: a counter that did not grow was accepted", alg)
		}
	}
}

func TestPasskeyRefusals(t *testing.T) {
	const rp, origin = "localhost", "http://localhost:8765"
	a := newAuthenticator(t, AlgES256)
	spki := a.spki()
	create := func(typ, challenge, org string) []byte { return clientJSON(typ, challenge, org) }
	cases := map[string]func() error{
		"wrong ceremony": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.get", "c", origin), a.authData(rp, true), spki, AlgES256)
			return err
		},
		"wrong challenge": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "other", origin), a.authData(rp, true), spki, AlgES256)
			return err
		},
		"wrong origin": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "c", "http://evil.example"), a.authData(rp, true), spki, AlgES256)
			return err
		},
		"other site": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "c", origin), a.authData("evil.example", true), spki, AlgES256)
			return err
		},
		"algorithm mismatch": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "c", origin), a.authData(rp, true), spki, AlgRS256)
			return err
		},
		"no credential": func() error {
			_, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "c", origin), a.authData(rp, false), spki, AlgES256)
			return err
		},
	}
	for name, run := range cases {
		if run() == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	a.flags = flagUserPresent // no user verification
	if _, err := VerifyRegistration(rp, origin, "c", create("webauthn.create", "c", origin), a.authData(rp, true), spki, AlgES256); err == nil {
		t.Error("without user verification: accepted")
	}
	a.flags = flagUserPresent | flagUserVerified
	p := Passkey{RPID: rp, PublicKey: base64.StdEncoding.EncodeToString(spki), Algorithm: AlgES256}
	ad, cd := a.authData(rp, false), clientJSON("webauthn.get", "c", origin)
	sig := a.sign(ad, cd)
	sig[len(sig)-1] ^= 1
	if _, err := VerifyAssertion(p, origin, "c", cd, ad, sig); err == nil {
		t.Error("a bad signature was accepted")
	}
	if _, err := ParseAuthData([]byte("short")); err == nil {
		t.Error("short authenticator data accepted")
	}
}
