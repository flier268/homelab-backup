package web

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// composeDatabase is an active service that runs a database. The editor
// writes dump and restore actions for the kinds it knows
// (web/src/domain/databases.ts).
type composeDatabase struct {
	Service string `json:"service"`
	// Kind: postgres, mysql, mariadb, mongodb, mssql or redis; "" for a
	// database whose image the editor has no scripts for.
	Kind string `json:"kind"`
	// Volumes and Paths are the raw data files. They are empty for redis:
	// its data directory is backed up like any other.
	Volumes []composeVolume `json:"volumes"`
	Paths   []composePath   `json:"paths"`
}

// databaseImages are the images whose tools and environment variables the
// scripts rely on. Images that only resemble them (bitnami, linuxserver,
// TimescaleDB, Immich's PostgreSQL) need other steps.
var databaseImages = map[string]string{
	"postgres":                       "postgres",
	"postgis/postgis":                "postgres",
	"pgvector/pgvector":              "postgres",
	"mysql":                          "mysql",
	"mariadb":                        "mariadb",
	"mongo":                          "mongodb",
	"mcr.microsoft.com/mssql/server": "mssql",
	"redis":                          "redis",
	"valkey/valkey":                  "redis",
}

// databaseNames are the last components of other database images.
var databaseNames = []string{
	"clickhouse-server", "couchdb", "elasticsearch", "influxdb", "mariadb", "mongodb", "mongodb-community-server",
	"mysql", "mysql-server", "neo4j", "opensearch", "percona", "percona-server", "pg-gvm", "postgres", "postgresql",
	"timescaledb", "timescaledb-ha",
}

// databaseDirs are the container directories holding raw data, by kind.
var databaseDirs = map[string][]string{
	"mysql":   {"/var/lib/mysql"},
	"mariadb": {"/var/lib/mysql"},
	"mongodb": {"/data/db", "/data/configdb"},
	"mssql":   {"/var/opt/mssql", "/var/opt/mssql/data", "/var/opt/mssql/log", "/var/opt/mssql/secrets"},
}

// imageRepository returns image without its tag, digest and Docker Hub
// prefix; "" when a variable is part of the name.
func (p *composeParser) imageRepository(image string) string {
	if expanded, ok := p.expand(image); ok {
		image = expanded
	} else {
		image = image[:strings.IndexByte(image, '$')]
		if strings.LastIndexAny(image, ":@") <= strings.LastIndexByte(image, '/') {
			return ""
		}
		// Only the version is unknown.
	}
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		image = image[:i]
	}
	for _, prefix := range []string{"docker.io/", "index.docker.io/", "mirror.gcr.io/", "public.ecr.aws/docker/"} {
		image = strings.TrimPrefix(image, prefix)
	}
	return strings.TrimPrefix(image, "library/")
}

// environmentValue reads one variable of a service's environment, a
// mapping or a list of KEY=VALUE.
func environmentValue(environment any, key string) (string, bool) {
	if value, ok := mapping(environment)[key].(string); ok {
		return value, true
	}
	for _, item := range stringItems(environment) {
		if value, ok := strings.CutPrefix(item, key+"="); ok {
			return value, true
		}
	}
	return "", false
}

// serverCommands start the database; another command (mongosh, psql, sh)
// makes the service a client or a one-time job.
var serverCommands = []string{"docker-entrypoint.sh", "postgres", "mysqld", "mysqld_safe", "mariadbd", "mongod", "sqlservr"}

func (s *composeService) runsServer() bool {
	return s.command == "" || s.command[0] == '-' || slices.Contains(serverCommands, filepath.Base(s.command))
}

var postgresVersionDir = regexp.MustCompile(`^/var/lib/postgresql/[0-9]+(/|$)`)

// databaseData reports whether the mount at target holds raw data of s.
// Other directories, such as certificates below /var/lib/postgresql, are
// ordinary sources. below is the data directory inside the mount when that
// is not the whole mount.
func (p *composeParser) databaseData(kind string, s *composeService, target string) (below string, ok bool) {
	if kind != "postgres" {
		// A directory bound to /data/configdb holds configuration files.
		return "", slices.Contains(databaseDirs[kind], target) && (target != "/data/configdb" || s.mounts[target].kind != "bind")
	}
	if pgdata, ok := p.expand(s.pgdata); ok && pgdata != "" && target != "/" {
		pgdata = filepath.Clean(pgdata)
		if within(target, pgdata) {
			return "", true
		}
		if within(pgdata, target) {
			return strings.TrimPrefix(pgdata, target+"/"), true
		}
	}
	// PostgreSQL 18 uses a directory per major version.
	return "", target == "/var/lib/postgresql" || within(target, "/var/lib/postgresql/data") || postgresVersionDir.MatchString(target)
}

// databaseImage returns the kind of s and whether its image is a database.
func (p *composeParser) databaseImage(s *composeService) (kind string, named bool) {
	repository := p.imageRepository(s.image)
	kind = databaseImages[repository]
	return kind, kind != "" || slices.Contains(databaseNames, repository[strings.LastIndexByte(repository, '/')+1:])
}

// commonDataDir reports whether target is where database images keep data.
func commonDataDir(target string) bool {
	return within(target, "/var/lib/postgresql") || slices.Contains([]string{"/var/lib/mysql", "/data/db", "/var/opt/mssql"}, target)
}

// databaseSources returns what the services with a database image mount
// as their data. Another image mounting the same (Greenbone's gvmd next to
// pg-gvm, a backup sidecar) is not a database of its own.
func (p *composeParser) databaseSources() map[string]bool {
	sources := map[string]bool{}
	for _, s := range p.services {
		if _, named := p.databaseImage(s); !named {
			continue
		}
		for target, mount := range s.mounts {
			if commonDataDir(target) {
				sources[mount.source] = true
			}
		}
	}
	return sources
}

// collectDatabase adds s to the databases when it is one and takes its raw
// data out of s.mounts. raw collects the volumes taken.
func (p *composeParser) collectDatabase(name string, s *composeService, raw map[string]bool) {
	kind, named := p.databaseImage(s)
	hasData := slices.ContainsFunc(sortedKeys(s.mounts), func(target string) bool {
		if kind == "redis" {
			return target == "/data"
		}
		if kind != "" {
			_, ok := p.databaseData(kind, s, target)
			return ok
		}
		return commonDataDir(target) && (named || !p.serverData[s.mounts[target].source])
	})
	// Redis without a volume is a cache.
	if !hasData && (!named || kind == "redis" || !s.runsServer()) {
		return
	}
	database := composeDatabase{Service: name, Kind: kind, Volumes: []composeVolume{}}
	p.database = name
	defer func() { p.database = "" }()
	var paths []composeUse
	for _, target := range sortedKeys(s.mounts) {
		mount := s.mounts[target]
		below, ok := p.databaseData(kind, s, target)
		if kind == "" || !ok {
			continue
		}
		switch mount.kind {
		case "bind":
			path := mount.source
			if !filepath.IsAbs(path) {
				path = filepath.Join(p.dir, path)
			}
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				continue // a configuration file mounted into the data directory
			}
			source := mount.source
			if _, err := os.Stat(filepath.Join(path, below)); err == nil && below != "" {
				source = strings.TrimSuffix(source, "/") + "/" + below
			}
			paths = append(paths, composeUse{source, name})
		case "volume":
			raw[mount.source] = true
			volume, ok := p.volume(mount.source)
			volume.Data = strings.Trim(mount.subpath+"/"+below, "/")
			if mount.subpath != "" {
				p.subpaths[mount.source] = true
			}
			if ok && !slices.Contains(database.Volumes, volume) {
				database.Volumes = append(database.Volumes, volume)
			}
		case "anonymous":
			p.skip(name+":"+mount.source, mount.kind)
		default:
			p.skip(mount.source, mount.kind)
		}
		delete(s.mounts, target)
	}
	database.Paths = p.hostPaths(paths)
	p.out.Databases = append(p.out.Databases, database)
}
