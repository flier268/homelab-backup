package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHealthchecksIsTestedThenSaved(t *testing.T) {
	f, opsFile := newNotificationsFixture(t)
	const api = "/api/notifications/healthchecks"
	const secret = "https://hc-ping.com/0123-secret"
	base := readFile(t, f.cfg)
	status := func() *HealthchecksStatus { return notifications(t, f).Healthchecks }
	var sent []string
	prev := sendHealthchecksTest
	sendHealthchecksTest = func(raw string) error { sent = append(sent, raw); return nil }
	t.Cleanup(func() { sendHealthchecksTest = prev })

	first := status()
	if first.URLFile.Path != nil || first.URLFile.Exists {
		t.Fatalf("%+v", first)
	}
	if r := f.call("POST", api+"/test", "", healthchecksTest{}); r.Code != 422 {
		t.Fatalf("%+v", r)
	}
	if r := f.call("POST", api+"/test", "", healthchecksTest{URL: "https://example.org/secret"}); r.Code != 422 || strings.Contains(r.Problems[0], "secret") {
		t.Fatalf("%+v", r)
	}
	if r := f.call("POST", api+"/test", "", healthchecksTest{URL: " " + secret}); r.Code != 200 || len(sent) != 1 || sent[0] != secret || readFile(t, f.cfg) != base {
		t.Fatalf("%+v %v", r, sent)
	}

	path := filepath.Join(f.dir, "etc", "notify-url")
	for name, w := range map[string]healthchecksWrite{
		"no URL":      {URLFile: path},
		"no file":     {URL: secret},
		"relative":    {URL: secret, URLFile: "notify-url"},
		"webhook's":   {URL: secret, URLFile: opsFile},
		"config.yaml": {URL: secret, URLFile: f.cfg},
	} {
		if r := f.call("PUT", api, first.Version, w); r.Code != 422 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if readFile(t, f.cfg) != base {
		t.Fatal("a refused setting was written")
	}

	// Another tab saves something else first: kept, and no conflict.
	changed := strings.Replace(base, "host_id: a", "host_id: b # note", 1)
	os.WriteFile(f.cfg, []byte(changed), 0o600)
	if r := f.call("PUT", api, first.Version, healthchecksWrite{URL: secret, URLFile: path}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	if got := readFile(t, f.cfg); got != strings.Replace(changed, "alert:\n", "alert:\n  notify_url_file: \""+path+"\"\n", 1) {
		t.Fatalf("%s", got)
	}
	if info, _ := os.Stat(path); readFile(t, path) != secret+"\n" || info.Mode().Perm() != 0o600 {
		t.Fatal("wrong URL file")
	}
	saved := status()
	if !saved.URLFile.Exists || saved.URLFile.Error != nil {
		t.Fatalf("%+v", saved)
	}
	if r := f.call("POST", api+"/test", "", healthchecksTest{}); r.Code != 200 || len(sent) != 2 || sent[1] != secret {
		t.Fatalf("%+v %v", r, sent)
	}
	// A tab opened before that is refused.
	for _, method := range []string{"PUT", "DELETE"} {
		if r := f.call(method, api, first.Version, healthchecksWrite{URL: secret, URLFile: path}); r.Code != 412 {
			t.Fatalf("%s: %+v", method, r)
		}
	}
	if r := f.call("DELETE", api+"?url_file=1", saved.Version, nil); r.Code != 200 || readFile(t, f.cfg) != changed {
		t.Fatalf("%+v\n%s", r, readFile(t, f.cfg))
	}
	if left, _ := filepath.Glob(path + "*"); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
	if strings.Contains(auditText(t, f), "0123-secret") {
		t.Fatal("the URL is in the audit log")
	}
}

func TestEditNotifyURLFile(t *testing.T) {
	head := "version: 1\nhost_id: a # host\n"
	const set = "notify_url_file: \"/n\"\n"
	for _, tc := range []struct{ name, in, path, want string }{
		{"no alert", head, "/n", head + "alert:\n  " + set},
		{"empty alert", head + "alert: {}\n", "/n", head + "alert:\n  " + set},
		{"no field", head + "alert: # c\n    max_lock_age: 13h\n", "/n", head + "alert: # c\n    " + set + "    max_lock_age: 13h\n"},
		{"replace", head + "alert:\n  notify_url_file: /old # url\n  max_lock_age: 13h\n", "/n",
			head + "alert:\n  notify_url_file: \"/n\" # url\n  max_lock_age: 13h\n"},
		{"remove", head + "alert:\n  # x\n  notify_url_file: /old\n  max_lock_age: 13h\n", "", head + "alert:\n  # x\n  max_lock_age: 13h\n"},
		{"remove only", head + "alert: # c\n  notify_url_file: /old\ncheck: {}\n", "", head + "alert: {} # c\ncheck: {}\n"},
	} {
		if got, err := editNotifyURLFile(tc.in, tc.path); err != nil || got != tc.want {
			t.Errorf("%s: %v\n%s", tc.name, err, got)
		}
	}
	for _, in := range []string{"alert: {max_lock_age: 13h}\n", "alert:\n  notify_url_file: >-\n    /old\n"} {
		if got, err := editNotifyURLFile(head+in, "/n"); err == nil {
			t.Errorf("accepted:\n%s", got)
		}
	}
}
