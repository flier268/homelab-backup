package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

const (
	// selfSignedValidity stays below the 825 days Apple accepts.
	selfSignedValidity = 730 * 24 * time.Hour
	// selfSignedRenew is how long before its end a certificate is replaced.
	selfSignedRenew = 30 * 24 * time.Hour
)

// SelfSignedPath holds the generated certificate and its key (PEM, 0600).
// It is kept so that a browser's exception survives a restart.
func SelfSignedPath() string { return filepath.Join(Dir, "self-signed.pem") }

// certNames are the names of the self-signed certificate: those hostAllowed
// accepts, without ports. Names a certificate cannot hold are left out.
func (s Settings) certNames() (dns []string, ips []net.IP) {
	listen, _, _ := net.SplitHostPort(s.Listen)
	names := []string{"localhost", "127.0.0.1", "::1"}
	if !isWildcard(listen) {
		names = append(names, listen)
	}
	for _, t := range s.TrustedHosts {
		if host, _, err := net.SplitHostPort(t); err == nil {
			t = host
		}
		names = append(names, strings.Trim(t, "[]"))
	}
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.ToLower(name)
		addr, err := netip.ParseAddr(name)
		if err == nil {
			addr = addr.Unmap().WithZone("")
			name = addr.String()
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if err == nil {
			ips = append(ips, net.IP(addr.AsSlice()))
		} else if name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-_.") == "" {
			dns = append(dns, name)
		}
	}
	return dns, ips
}

// selfSignedUsable reports whether leaf has every name and is not about to
// expire.
func selfSignedUsable(leaf *x509.Certificate, dns []string, ips []net.IP, now time.Time) bool {
	if now.Add(selfSignedRenew).After(leaf.NotAfter) {
		return false
	}
	for _, name := range dns {
		if !slices.Contains(leaf.DNSNames, name) {
			return false
		}
	}
	for _, ip := range ips {
		if !slices.ContainsFunc(leaf.IPAddresses, ip.Equal) {
			return false
		}
	}
	return true
}

// loadSelfSigned returns the certificate stored at path, or a new one when
// that is missing, unreadable, not private, about to expire or lacks a name.
// A new one that cannot be stored is still used, until the next restart.
func loadSelfSigned(path string, settings Settings, now time.Time, logger *log.Logger) (*tls.Certificate, error) {
	dns, ips := settings.certNames()
	text, err := security.ReadControlText(path, security.ControlFileOptions{Private: true})
	if err == nil {
		var cert tls.Certificate
		if cert, err = tls.X509KeyPair([]byte(text), []byte(text)); err == nil && selfSignedUsable(cert.Leaf, dns, ips, now) {
			return &cert, nil
		}
	}
	if err != nil && !errs.Is(err, errs.NotFound) {
		logger.Printf("replacing the stored self-signed certificate: %v", err)
	}
	data, err := newSelfSigned(dns, ips, now)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, errs.Failedf("cannot load the new self-signed certificate: %w", err)
	}
	if err := security.AtomicWriteFile(path, data); err != nil {
		logger.Print(errs.FormatRemediable("cannot store the self-signed certificate (browsers will warn again after a restart)", err))
	}
	return &cert, nil
}

// newSelfSigned returns a new certificate and its key as PEM. It is not a
// CA, so trusting it in a browser trusts this server only.
func newSelfSigned(dns []string, ips []net.IP, now time.Time) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, errs.Failedf("cannot create a TLS key: %w", err)
	}
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "homelab-backup self-signed"},
		NotBefore:             now.Add(-24 * time.Hour), // clients with a slow clock
		NotAfter:              now.Add(selfSignedValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, errs.Failedf("cannot create a self-signed certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, errs.Failedf("cannot encode the TLS key: %w", err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(data, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...), nil
}

// fingerprint is the SHA-256 fingerprint as browsers show it.
func fingerprint(cert *tls.Certificate) string {
	sum := sha256.Sum256(cert.Certificate[0])
	return strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
}
