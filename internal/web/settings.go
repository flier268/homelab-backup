package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

// Dir holds the web UI's settings and password. It is a variable for tests.
var Dir = "/etc/homelab-backup-web"

// SettingsPath and PasswordPath are the files below Dir.
func SettingsPath() string { return filepath.Join(Dir, "web.yaml") }

// PasswordPath is the administrator password hash.
func PasswordPath() string { return filepath.Join(Dir, "admin-password") }

// FactorsPath holds the sign-in factors besides the password (TOTP and
// passkeys); NewServer derives the same name from the password path.
func FactorsPath() string { return filepath.Join(Dir, "factors.json") }

// StateDir holds the task records and the audit log. It is a variable
// for tests.
var StateDir = "/var/lib/homelab-backup/web"

// DefaultListen is the address used when web.yaml does not set one.
const DefaultListen = "127.0.0.1:8765"

// Settings are the contents of web.yaml.
type Settings struct {
	Listen string
	// Idle signs a browser out after this long without user activity.
	Idle time.Duration
	// MaxAge signs a browser out this long after sign-in.
	MaxAge time.Duration
	// AllowRemote is "" (loopback only), "true" (HTTPS) or "insecure".
	AllowRemote string
	// TLSCert and TLSKey are optional; see certReloader for the
	// self-signed certificate used without a usable pair.
	TLSCert string
	TLSKey  string
	// TrustedHosts are extra Host header values (host or host:port), e.g.
	// the name a reverse proxy forwards.
	TrustedHosts []string
	// TrustedProxies are the reverse proxies (IP addresses or CIDR ranges)
	// whose X-Forwarded-For and X-Forwarded-Proto are believed.
	TrustedProxies []netip.Prefix
}

// DefaultSettings are used for every field web.yaml omits.
func DefaultSettings() Settings {
	return Settings{Listen: DefaultListen, Idle: 15 * time.Minute, MaxAge: 12 * time.Hour}
}

// TLS reports whether the server serves HTTPS: with certificate files, or
// for other hosts unless allow_remote is insecure. A loopback address
// without certificate files stays plain HTTP (SSH tunnel, reverse proxy).
func (s Settings) TLS() bool {
	host, _, _ := net.SplitHostPort(s.Listen)
	return s.TLSCert != "" || (s.AllowRemote == "true" && !isLoopback(host))
}

var settingsFields = []string{"listen", "idle_timeout", "session_max_age", "allow_remote", "tls_cert_file", "tls_key_file", "trusted_hosts", "trusted_proxies"}

// LoadSettings reads web.yaml; a missing file (or directory) means the
// defaults.
func LoadSettings(path string) (Settings, error) {
	// Before "web passwd" the directory itself may not exist yet.
	if _, err := os.Lstat(filepath.Dir(path)); errors.Is(err, fs.ErrNotExist) {
		return DefaultSettings(), nil
	}
	text, err := security.ReadControlText(path, security.ControlFileOptions{})
	if errs.Is(err, errs.NotFound) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	return ParseSettings(text, path)
}

// ParseSettings parses and validates web.yaml content.
func ParseSettings(text, name string) (Settings, error) {
	s := DefaultSettings()
	v, err := config.ParseYAML(text)
	if err != nil {
		return s, errs.Invalidf("%s: %v", name, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return s, errs.Invalidf("%s must contain a YAML mapping", name)
	}
	for k := range m {
		if !contains(settingsFields, k) {
			return s, errs.Invalidf("%s: unsupported field %s", name, k)
		}
	}
	str := func(key string) (string, error) {
		v, present := m[key]
		if !present {
			return "", nil
		}
		s, ok := v.(string)
		if !ok {
			return "", errs.Invalidf("%s: %s must be a string", name, key)
		}
		return s, nil
	}
	duration := func(key string, def time.Duration) (time.Duration, error) {
		raw, err := str(key)
		if err != nil || raw == "" {
			return def, err
		}
		d, err := time.ParseDuration(raw)
		if err != nil {
			return 0, errs.Invalidf("%s: %s must be a duration such as 15m: %v", name, key, err)
		}
		return d, nil
	}
	if listen, err := str("listen"); err != nil {
		return s, err
	} else if listen != "" {
		s.Listen = listen
	}
	if s.Idle, err = duration("idle_timeout", s.Idle); err != nil {
		return s, err
	}
	if s.MaxAge, err = duration("session_max_age", s.MaxAge); err != nil {
		return s, err
	}
	switch v := m["allow_remote"].(type) {
	case nil:
	case bool:
		if v {
			s.AllowRemote = "true"
		}
	case string:
		if v != "insecure" {
			return s, errs.Invalidf("%s: allow_remote must be true, false or insecure", name)
		}
		s.AllowRemote = v
	default:
		return s, errs.Invalidf("%s: allow_remote must be true, false or insecure", name)
	}
	if s.TLSCert, err = str("tls_cert_file"); err != nil {
		return s, err
	}
	if s.TLSKey, err = str("tls_key_file"); err != nil {
		return s, err
	}
	if raw, present := m["trusted_hosts"]; present {
		list, ok := raw.([]any)
		if !ok {
			return s, errs.Invalidf("%s: trusted_hosts must be a list of host names", name)
		}
		for _, item := range list {
			h, ok := item.(string)
			if !ok || h == "" || strings.ContainsAny(h, "/ \t") {
				return s, errs.Invalidf("%s: trusted_hosts must be a list of host names", name)
			}
			s.TrustedHosts = append(s.TrustedHosts, strings.ToLower(h))
		}
	}
	if raw, present := m["trusted_proxies"]; present {
		list, ok := raw.([]any)
		if !ok {
			return s, errs.Invalidf("%s: trusted_proxies must be a list of IP addresses or CIDR ranges", name)
		}
		for _, item := range list {
			text, _ := item.(string)
			p, err := parseProxy(text)
			if err != nil {
				return s, errs.Invalidf("%s: trusted_proxies: %q is not an IP address or CIDR range", name, text)
			}
			s.TrustedProxies = append(s.TrustedProxies, p)
		}
	}
	return s, s.validate(name)
}

// parseProxy reads "192.0.2.1", "::1" or "10.0.0.0/8".
func parseProxy(text string) (netip.Prefix, error) {
	if strings.Contains(text, "/") {
		p, err := netip.ParsePrefix(text)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

// trustedProxy reports whether addr is one of TrustedProxies.
func (s Settings) trustedProxy(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range s.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (s Settings) validate(name string) error {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil || port == "" {
		return errs.Invalidf("%s: listen must be HOST:PORT, e.g. %s", name, DefaultListen)
	}
	if (s.TLSCert == "") != (s.TLSKey == "") {
		return errs.Invalidf("%s: set both tls_cert_file and tls_key_file, or neither", name)
	}
	for _, p := range []string{s.TLSCert, s.TLSKey} {
		if p != "" && !strings.HasPrefix(p, "/") {
			return errs.Invalidf("%s: TLS files must be absolute paths", name)
		}
	}
	if isWildcard(host) && len(s.TrustedHosts) == 0 {
		return errs.Invalidf("%s: listen %s accepts any address; list the names or IP addresses browsers use in trusted_hosts (other Host headers are refused)", name, s.Listen)
	}
	if !isLoopback(host) && s.AllowRemote == "" {
		return errs.Invalidf("%s: listen %s is reachable from other hosts; set allow_remote: true (HTTPS, self-signed without tls_cert_file) or allow_remote: insecure, or use an SSH tunnel to %s", name, s.Listen, DefaultListen)
	}
	if s.Idle < time.Minute || s.Idle > 24*time.Hour {
		return errs.Invalidf("%s: idle_timeout must be between 1m and 24h", name)
	}
	if s.MaxAge < s.Idle || s.MaxAge > 30*24*time.Hour {
		return errs.Invalidf("%s: session_max_age must be at least idle_timeout and at most 720h", name)
	}
	return nil
}

// isLoopback reports whether a listen host only accepts local connections.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isWildcard reports whether a listen host accepts every local address.
func isWildcard(host string) bool {
	ip := net.ParseIP(host)
	return host == "" || (ip != nil && ip.IsUnspecified())
}

// URL is the address to open in a browser. For a wildcard listen address
// it uses the first trusted host.
func (s Settings) URL() string {
	host, port, _ := net.SplitHostPort(s.Listen)
	if isWildcard(host) && len(s.TrustedHosts) > 0 {
		if h, p, err := net.SplitHostPort(s.TrustedHosts[0]); err == nil {
			host, port = h, p
		} else {
			host = s.TrustedHosts[0]
		}
	}
	scheme := "http"
	if s.TLS() {
		scheme = "https"
	} else if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		// The same server, but passkeys need a host name (and plain
		// http is a secure context only on localhost).
		host = "localhost"
	}
	return fmt.Sprintf("%s://%s/", scheme, net.JoinHostPort(host, port))
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
