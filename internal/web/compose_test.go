package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestComposeSummary(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	dir := filepath.Join(f.services, "new")
	os.Remove(filepath.Join(dir, "compose.yaml"))
	for _, d := range []string{"data/sub", "media", "other"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	os.Symlink("data", filepath.Join(dir, "link"))
	for name, text := range map[string]string{
		"db.secret": "hunter2\n", "spare.conf": "x\n",
		"app.env": "TOKEN=hunter2\n",
		".env":    "export MEDIA='./media' # library\nPASSWORD=hunter2\nCHAIN=${MEDIA}/x\n",
		"docker-compose.yml": `
services:
  db:
    image: postgres
    secrets: [db-password]
    environment: {POSTGRES_PASSWORD: hunter2}
    volumes: ["db-data:/var/lib/postgresql/data", "/scratch", "/var/run/docker.sock:/var/run/docker.sock"]
  web:
    env_file: [.env, {path: app.env}]
    volumes:
      - ${DATA:-./data}:/data
      - ./data/sub:/sub:ro
      - ${MEDIA}:/media
      - ${CHAIN}:/chain
      - .:/src
      - ./link:/link
      - ./gone:/gone
      - /mnt/nas:/nas
      - ./other:/replaced
      - {type: volume, source: shared, target: /shared}
      - {type: tmpfs, target: /tmp}
  debug:
    profiles: [debug]
    volumes: ["debug-data:/data"]
secrets:
  db-password: {file: ./db.secret}
configs:
  spare: {file: ./spare.conf}
volumes:
  db-data:
  debug-data:
  unused:
  shared: {external: true, name: company_shared}
`,
		"compose.override.yaml": "services:\n  web:\n    volumes: ['cache:/replaced']\n  worker: {image: x, volumes: ['./data/sub:/in']}\nvolumes: {cache: {}}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := f.call("GET", "/api/manifest?dir=new", "", nil)
	if got.Code != 200 || got.Doc.Exists || got.Doc.Compose == nil {
		t.Fatalf("%+v", got)
	}
	c := *got.Doc.Compose
	want := composeSummary{
		Files: []string{"docker-compose.yml", "compose.override.yaml"}, EnvFile: ".env",
		Services: []string{"db", "debug", "web", "worker"},
		Volumes:  []composeVolume{{Key: "cache"}, {Key: "shared", Name: "company_shared"}},
		Paths: []composePath{{"app.env", true, []string{"web"}}, {"data", false, []string{"web", "worker"}},
			{"db.secret", true, []string{"db"}}, {"media", false, []string{"web"}}, {"spare.conf", true, []string{}}},
		Databases: []composeDatabase{{Service: "db", Kind: "postgres", Volumes: []composeVolume{{Key: "db-data"}}, Paths: []composePath{}}},
	}
	skipped := map[string]string{}
	for _, s := range c.Skipped {
		skipped[s.Value] = s.Reason
	}
	c.Skipped = nil
	if !reflect.DeepEqual(c, want) {
		t.Errorf("got %+v\nwant %+v", c, want)
	}
	if want := map[string]string{"db:/scratch": "anonymous", "debug": "profile", "${CHAIN}:/chain": "variable",
		".": "control", "./link": "special", "./gone": "missing", "/mnt/nas": "outside"}; !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped %v", skipped)
	}

	summary := func(query string) (composeSummary, string) {
		t.Helper()
		w := f.do(req{method: "GET", path: "/api/compose?dir=new" + query, cookie: f.cookie})
		var out composeSummary
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return out, w.Body.String()
	}
	if _, body := summary(""); strings.Contains(body, "hunter2") {
		t.Errorf("secret in %s", body)
	}
	// Only the chosen files count.
	if one, _ := summary("&file=compose.override.yaml"); len(one.Services) != 2 || one.EnvFile != "" {
		t.Errorf("%+v", one)
	}
	if bad, body := summary("&file=missing.yaml"); bad.Error == "" || !strings.Contains(body, `"volumes":[]`) {
		t.Errorf("%s", body)
	}
	os.WriteFile(filepath.Join(dir, ".env"), []byte("COMPOSE_FILE=docker-compose.yml\nCOMPOSE_PROFILES=debug\n"), 0o600)
	if env, _ := summary(""); len(env.Files) != 1 || len(env.Volumes) != 2 || env.Volumes[0].Key != "debug-data" {
		t.Errorf("%+v", env)
	}
	// The env file holds secrets: only root may read it.
	os.Chmod(filepath.Join(dir, ".env"), 0o644)
	if bad, _ := summary("&file=docker-compose.yml&env_file=.env"); !strings.Contains(bad.Error, "group/others") ||
		!strings.Contains(bad.Error, "chmod 600") {
		t.Errorf("readable env file: %+v", bad)
	}
	os.Chmod(filepath.Join(dir, ".env"), 0o600)
	if w := f.do(req{method: "GET", path: "/api/compose?dir=../etc", cookie: f.cookie}); w.Code != 400 {
		t.Errorf("outside: %d", w.Code)
	}
	if w := f.do(req{method: "GET", path: "/api/compose?dir=new"}); w.Code != 401 {
		t.Errorf("signed out: %d", w.Code)
	}
	// The server accepts what the editor prefills (web/src/domain/compose.ts).
	prefilled := `version: 1
service: new
schedule: {cron: "0 3 * * *"}
retention: {keep_last: 3}
compose: {files: [docker-compose.yml, compose.override.yaml], env_file: .env}
consistency: {mode: live, timeout: 120}
sources:
  paths:
    - {id: compose, path: docker-compose.yml, required: true}
    - {id: compose-2, path: compose.override.yaml, required: true}
    - {id: config-new, path: .env, required: true}
    - {id: config-web, path: app.env, required: true}
    - {id: data, path: data, required: true}
    - {id: data-2, path: media, required: true}
  volumes:
    - {id: cache, compose_volume: cache, required: true}
    - {id: db-data, compose_volume: db-data, required: true}
    - {id: shared, name: company_shared, required: true}
`
	if saved := f.call("PUT", "/api/manifest?dir=new", absentETag, fileWrite{prefilled}); saved.Code != 200 {
		t.Errorf("save: %+v", saved)
	}
	// An existing manifest is never prefilled.
	if app := f.call("GET", "/api/manifest?dir=app", "", nil); app.Doc.Compose != nil {
		t.Errorf("%+v", app.Doc.Compose)
	}
}
