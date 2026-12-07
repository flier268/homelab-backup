package web

import (
	"crypto/tls"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// certReloader serves the configured TLS certificate and reloads it when
// either file changes (a renewed certificate needs no restart). A renewal
// that cannot be loaded (the key not written yet, say) keeps the previous
// certificate and is tried again on a later connection. While there is no
// usable certificate (none configured, none loaded yet, or expired) it
// serves a self-signed one.
type certReloader struct {
	settings       Settings
	selfSignedPath string
	log            *log.Logger
	now            func() time.Time // replaced by tests

	// selfSigned is whether the last connection got the self-signed one.
	selfSigned atomic.Bool

	mu       sync.Mutex
	cert     *tls.Certificate // the configured certificate, once loaded
	fallback *tls.Certificate // the self-signed certificate, once needed
	current  *tls.Certificate // the one being served
	stamp    string           // mtimes and sizes of the loaded files
	checked  time.Time        // last refresh
	problem  string           // the last load error (logged once)
}

func newCertReloader(settings Settings, selfSignedPath string, logger *log.Logger) *certReloader {
	return &certReloader{settings: settings, selfSignedPath: selfSignedPath, log: logger, now: time.Now}
}

func fileStamp(paths ...string) (string, error) {
	var stamp string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		stamp += fmt.Sprintf("%d/%d;", info.ModTime().UnixNano(), info.Size())
	}
	return stamp, nil
}

// load reads the configured files if they changed since the last load.
func (c *certReloader) load() error {
	stamp, err := fileStamp(c.settings.TLSCert, c.settings.TLSKey)
	if err != nil || stamp == c.stamp {
		return err
	}
	cert, err := tls.LoadX509KeyPair(c.settings.TLSCert, c.settings.TLSKey)
	if err != nil {
		return err
	}
	c.cert, c.stamp = &cert, stamp
	c.log.Printf("loaded the TLS certificate from %s", c.settings.TLSCert)
	return nil
}

// get is tls.Config.GetCertificate; "web serve" also calls it once at start.
func (c *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current != nil && time.Since(c.checked) < 5*time.Second {
		return c.current, nil
	}
	c.checked = time.Now()
	if c.settings.TLSCert != "" {
		problem := ""
		if err := c.load(); err != nil {
			problem = err.Error()
			if problem != c.problem {
				c.log.Printf("cannot load the TLS certificate: %v", err)
			}
		}
		c.problem = problem
	}
	now := c.now()
	// Only the end counts: before NotBefore this host's clock is likelier
	// wrong than the certificate, and the browser judges by its own clock.
	if c.cert != nil && now.Before(c.cert.Leaf.NotAfter) {
		c.current = c.cert
		c.selfSigned.Store(false)
		return c.current, nil
	}
	if c.fallback == nil || now.Add(selfSignedRenew).After(c.fallback.Leaf.NotAfter) {
		cert, err := loadSelfSigned(c.selfSignedPath, c.settings, now, c.log)
		if err != nil {
			return nil, err
		}
		c.fallback = cert
	}
	if c.current != c.fallback {
		reason := "tls_cert_file is not set"
		if c.cert != nil {
			reason = fmt.Sprintf("%s expired on %s", c.settings.TLSCert, c.cert.Leaf.NotAfter.Format(time.DateOnly))
		} else if c.settings.TLSCert != "" {
			reason = fmt.Sprintf("%s cannot be loaded", c.settings.TLSCert)
		}
		c.log.Printf("using a self-signed TLS certificate (%s); browsers will warn; SHA-256 fingerprint %s", reason, fingerprint(c.fallback))
	}
	c.current = c.fallback
	c.selfSigned.Store(true)
	return c.current, nil
}
