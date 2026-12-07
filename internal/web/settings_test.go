package web

import (
	"strings"
	"testing"
	"time"
)

func TestParseSettings(t *testing.T) {
	s, err := ParseSettings("listen: 127.0.0.1:9000\nidle_timeout: 5m\nsession_max_age: 1h\ntrusted_hosts: [Backup.LAN]\n", "web.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if s.Listen != "127.0.0.1:9000" || s.Idle != 5*time.Minute || s.MaxAge != time.Hour || len(s.TrustedHosts) != 1 || s.TrustedHosts[0] != "backup.lan" {
		t.Fatalf("%+v", s)
	}
	if s, err := ParseSettings("{}\n", "web.yaml"); err != nil || s.Listen != DefaultListen || s.Idle != 15*time.Minute || s.MaxAge != 12*time.Hour {
		t.Fatalf("%+v %v", s, err)
	}
	for _, ok := range []string{
		"listen: '[::1]:8765'\n",
		"listen: localhost:8765\n",
		"listen: 0.0.0.0:8765\nallow_remote: insecure\ntrusted_hosts: [nas]\n",
		"listen: 192.168.1.5:8765\nallow_remote: insecure\n",
		"listen: 192.168.1.5:8765\nallow_remote: true\n",
		"listen: 0.0.0.0:8765\nallow_remote: true\ntls_cert_file: /c\ntls_key_file: /k\ntrusted_hosts: [nas]\n",
	} {
		if _, err := ParseSettings(ok, "web.yaml"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for text, want := range map[string]string{
		"listen: 0.0.0.0:8765\nallow_remote: insecure\n":   "trusted_hosts",
		"listen: '[::]:8765'\nallow_remote: insecure\n":    "trusted_hosts",
		"listen: 0.0.0.0:8765\ntrusted_hosts: [nas]\n":     "SSH tunnel",
		"listen: 0.0.0.0:8765\nallow_remote: yes-please\n": "allow_remote must be",
		"listen: localhost\n":                              "HOST:PORT",
		"tls_cert_file: /c\n":                              "both",
		"tls_cert_file: c\ntls_key_file: k\n":              "absolute",
		"idle_timeout: 30s\n":                              "idle_timeout",
		"idle_timeout: 2h\nsession_max_age: 1h\n":          "session_max_age",
		"idle_timeout: soon\n":                             "duration",
		"bogus: 1\n":                                       "unsupported field bogus",
		"trusted_hosts: evil.example\n":                    "list",
		"- a\n":                                            "mapping",
	} {
		_, err := ParseSettings(text, "web.yaml")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

func TestLoadSettingsMissingFileMeansDefaults(t *testing.T) {
	for _, path := range []string{t.TempDir() + "/web.yaml", t.TempDir() + "/missing-dir/web.yaml"} {
		s, err := LoadSettings(path)
		if err != nil || s.Listen != DefaultListen {
			t.Fatalf("%s: %+v %v", path, s, err)
		}
	}
}

func TestTLSWithoutCertificateFiles(t *testing.T) {
	for text, want := range map[string]string{
		"{}\n":                 "http://localhost:8765/",
		"allow_remote: true\n": "http://localhost:8765/", // behind a reverse proxy
		"listen: 192.168.1.5:8765\nallow_remote: true\n":                       "https://192.168.1.5:8765/",
		"listen: 0.0.0.0:8765\nallow_remote: true\ntrusted_hosts: [nas.lan]\n": "https://nas.lan:8765/",
		"listen: 192.168.1.5:8765\nallow_remote: insecure\n":                   "http://192.168.1.5:8765/",
	} {
		s, err := ParseSettings(text, "web.yaml")
		if err != nil || s.URL() != want || s.TLS() != strings.HasPrefix(want, "https") {
			t.Errorf("%q: %s tls=%v %v, want %s", text, s.URL(), s.TLS(), err, want)
		}
	}
}

func TestURL(t *testing.T) {
	s := DefaultSettings()
	if s.URL() != "http://localhost:8765/" {
		t.Error(s.URL())
	}
	s.Listen, s.TLSCert = "[::1]:443", "/c"
	if s.URL() != "https://[::1]:443/" {
		t.Error(s.URL())
	}
	s.Listen, s.TLSCert, s.TrustedHosts = "0.0.0.0:8765", "", []string{"nas.lan"}
	if s.URL() != "http://nas.lan:8765/" {
		t.Error(s.URL())
	}
	s.TrustedHosts = []string{"backup.example:443"}
	if s.URL() != "http://backup.example:443/" {
		t.Error(s.URL())
	}
}
