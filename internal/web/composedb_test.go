package web

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestImageRepository(t *testing.T) {
	p := composeParser{env: map[string]string{"TAG": "17"}}
	for image, want := range map[string]string{
		"postgres": "postgres", "postgres:17-alpine": "postgres", "postgres:${TAG}": "postgres", "postgres:17-${X}": "postgres",
		"postgres:${X:?set it}": "postgres", "docker.io/library/mysql:8@sha256:ab": "mysql", "library/mongo": "mongo",
		"mcr.microsoft.com/mssql/server:2022-latest": "mcr.microsoft.com/mssql/server",
		"localhost:5000/postgres":                    "localhost:5000/postgres", "localhost:5000/${X}": "", "${IMAGE}": "", "": "",
	} {
		if got := p.imageRepository(image); got != want {
			t.Errorf("%q: got %q, want %q", image, got, want)
		}
	}
}

func TestComposeDatabases(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"data/pg", "maria", "redis", "pgroot/data", "certs"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	os.WriteFile(filepath.Join(dir, "pg.conf"), nil, 0o600)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`
services:
  app: {image: app, volumes: ["./data:/data", "ms:/backup", "both:/app"]}
  both: {image: postgres, environment: {PGDATA: /both/pg}, volumes: ["both:/both"]}
  cache: {image: "redis:8"}
  custom: {image: "postgres:${VERSION}", environment: [PGDATA=/pgroot/data], volumes: ["./pgroot:/pgroot"]}
  gvmd: {image: "registry.community.greenbone.net/community/gvmd:stable", volumes: ["gvm:/var/lib/postgresql"]}
  pg-gvm: {image: "registry.community.greenbone.net/community/pg-gvm:stable", volumes: ["gvm:/var/lib/postgresql"]}
  pg-gvm-migrator: {image: "registry.community.greenbone.net/community/pg-gvm-migrator:stable", volumes: ["gvm:/var/lib/postgresql"]}
  immich: {image: "ghcr.io/immich-app/postgres:14", volumes: ["immich:/var/lib/postgresql/data"]}
  maria: {image: "mariadb:11", volumes: ["./maria:/var/lib/mysql", "conf:/etc/mysql/conf.d"]}
  mongo: {image: mongo, volumes: ["/mnt/mongo:/data/db"]}
  mongo-init: {image: mongo, command: mongosh --host mongo}
  mssql: {image: "mcr.microsoft.com/mssql/server:2022-latest", volumes: ["ms:/var/opt/mssql", "bak:/var/opt/mssql/backup"]}
  pg: {image: "postgres:18", volumes: ["./data/pg:/var/lib/postgresql", "./pg.conf:/var/lib/postgresql/data/postgresql.conf", "./certs:/var/lib/postgresql/certs"]}
  sub: {image: mysql, volumes: [{type: volume, source: subs, target: /var/lib/mysql, volume: {subpath: my}}]}
  redis: {image: "valkey/valkey:8", volumes: ["./redis:/data"]}
volumes: {immich: {}, conf: {}, ms: {external: true, name: shared_ms}, bak: {}, both: {}, subs: {}, gvm: {}}
`), 0o600)
	p := composeParser{dir: dir, services: map[string]*composeService{}, volumes: map[string]map[string]any{},
		shared: map[string]string{}, refs: map[string][]string{}}
	if err := p.load([]string{"compose.yaml"}, ""); err != nil {
		t.Fatal(err)
	}
	p.collect()
	var got []string
	for _, d := range p.out.Databases {
		got = append(got, fmt.Sprint(d))
	}
	if want := []string{
		"{both postgres [{both  pg}] []}", "{custom postgres [] [{pgroot/data false [custom]}]}", "{immich  [] []}", "{maria mariadb [] [{maria false [maria]}]}",
		"{mongo mongodb [] []}", "{mssql mssql [{ms shared_ms }] []}", "{pg postgres [] [{data/pg false [pg]}]}", "{pg-gvm  [] []}", "{redis redis [] []}",
		"{sub mysql [{subs  my}] []}",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("databases\n%q, want\n%q", got, want)
	}
	if got := fmt.Sprint(p.out.Paths, p.out.Volumes, p.out.Skipped); got !=
		"[{certs false [pg]} {data false [app]} {pg.conf true [pg]} {redis false [redis]}] [{bak  } {both  } {conf  } {gvm  } {immich  } {subs  }] [{/mnt/mongo outside mongo}]" {
		t.Errorf("others %s", got)
	}
}
