package web

import (
	"crypto/tls"
	"fmt"
	"log"
	"os"
	"sync"
	"time"
)

// certReloader serves the TLS certificate and reloads it when either
// file changes (a renewed certificate needs no restart). A renewal that
// cannot be loaded (the key not written yet, say) keeps the previous
// certificate and is tried again on a later connection.
type certReloader struct {
	certFile, keyFile string
	log               *log.Logger

	mu      sync.Mutex
	cert    *tls.Certificate
	stamp   string    // mtimes and sizes of the loaded files
	checked time.Time // last stat
	failed  string    // stamp of the last failed load (logged once)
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

func (c *certReloader) load() error {
	stamp, err := fileStamp(c.certFile, c.keyFile)
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		return err
	}
	c.cert, c.stamp = &cert, stamp
	return nil
}

func (c *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) < 5*time.Second {
		return c.cert, nil
	}
	c.checked = time.Now()
	stamp, err := fileStamp(c.certFile, c.keyFile)
	if err != nil || stamp == c.stamp || stamp == c.failed {
		return c.cert, nil
	}
	if err := c.load(); err != nil {
		c.failed = stamp
		c.log.Printf("cannot reload the TLS certificate (keeping the current one): %v", err)
		return c.cert, nil
	}
	c.failed = ""
	c.log.Printf("reloaded the TLS certificate from %s", c.certFile)
	return c.cert, nil
}
