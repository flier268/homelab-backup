// Backup and restore actions for the databases of a Compose project
// (detected by internal/web/composedb.go).

import type { ComposeSummary } from '../api/types'
import backupScript from './databases/backup.sh?raw'
import mongodb from './databases/mongodb.sh?raw'
import mssql from './databases/mssql.sh?raw'
import mysql from './databases/mysql.sh?raw'
import postgres from './databases/postgres.sh?raw'
import redis from './databases/redis.sh?raw'
import restoreScript from './databases/restore.sh?raw'
import type { PathSource, ServiceManifest, VolumeSource } from './types'
import { pathsOverlap, servicePath } from './validation'

type ComposeDatabase = ComposeSummary['databases'][number]

const DUMP_ROOT = 'backup-dumps'
const ENGINES: Record<string, { title: string; script: string }> = {
  postgres: { title: 'PostgreSQL', script: postgres },
  mysql: { title: 'MySQL', script: mysql },
  mariadb: { title: 'MariaDB', script: mysql },
  mongodb: { title: 'MongoDB', script: mongodb },
  mssql: { title: 'SQL Server', script: mssql },
  redis: { title: 'Redis／Valkey', script: redis },
}

export function databaseTitle({ service, kind }: ComposeDatabase): string {
  return ENGINES[kind] ? `${service}（${ENGINES[kind].title}）` : service
}

export function isSupported({ kind }: ComposeDatabase): boolean {
  return kind in ENGINES
}

function actionName(operation: 'backup' | 'restore', { service }: ComposeDatabase): string {
  return `database-${operation}-${service}`
}

export function hasDatabaseAction(manifest: ServiceManifest, database: ComposeDatabase): boolean {
  return !!manifest.actions?.backup?.before?.some(({ name }) => name === actionName('backup', database))
}

/** Dumped databases do not need their raw data files in the backup. */
export function isDumped(manifest: ServiceManifest, database: ComposeDatabase): boolean {
  return database.kind !== 'redis' && hasDatabaseAction(manifest, database)
}

function quote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

/** Drops the shebang and the comments right after it. */
function body(script: string): string {
  return script.replace(/^(#.*\n)+/, '').trimEnd()
}

/** The same Compose command backupctl runs (internal/manifest ComposeCmd). */
function prologue(manifest: ServiceManifest, { service, kind }: ComposeDatabase): string {
  const { files = ['compose.yaml'], env_file: envFile } = manifest.compose ?? {}
  return `PATH="$PATH:/snap/bin:/var/lib/snapd/snap/bin"
docker="\${BACKUPCTL_DOCKER_COMMAND:-docker}"
compose=("$docker" compose --project-directory "$PWD" --env-file ${quote(envFile?.trim() ? envFile : '/dev/null')}${files.map((file) => ` -f ${quote(file)}`).join('')})
service=${quote(service)}
IFS= read -r -d '' engine_script <<'ENGINE' || true
${body(ENGINES[kind].script)}
ENGINE
`
}

/** Excludes relative to a source that keep the databases' files out of it. */
export function databaseExcludes(path: string, directory: string, databases: ComposeDatabase[]): string[] {
  const root = `${servicePath(path, directory)}/`
  return databases.flatMap((database) => database.paths)
    .map((data) => servicePath(data.path, directory))
    .filter((data) => data.startsWith(root))
    .map((data) => `/${data.slice(root.length)}/**`)
}

export function volumeExcludes(key: string, databases: ComposeDatabase[]): string[] {
  return databases.flatMap((database) => database.volumes)
    .flatMap((volume) => (volume.key === key && volume.data ? [`/${volume.data}/**`] : []))
}

function isVolume(source: VolumeSource, { key, name }: { key: string; name?: string }): boolean {
  return name ? source.name === name : source.compose_volume === key
}

/**
 * Undoes the excludes of addDatabaseActions for databases whose actions
 * were deleted. Returns the number of sources changed.
 */
export function includeRawFiles(manifest: ServiceManifest, compose: ComposeSummary, directory: string): number {
  const databases = compose.databases.filter((database) => !isDumped(manifest, database))
  let changed = 0
  const restore = (source: PathSource | VolumeSource, excludes: string[]): void => {
    if (!source.exclude?.some((item) => excludes.includes(item))) return
    source.exclude = source.exclude.filter((item) => !excludes.includes(item))
    if (!source.exclude.length) delete source.exclude
    changed += 1
  }
  manifest.sources?.paths.forEach((source) => restore(source, databaseExcludes(source.path, directory, databases)))
  manifest.sources?.volumes.forEach((source) => {
    const volume = databases.flatMap((database) => database.volumes).find((item) => isVolume(source, item))
    if (volume) restore(source, volumeExcludes(volume.key, databases))
  })
  return changed
}

/**
 * Adds the missing actions of every supported database, and the dump
 * directory as a source. The raw files of a dumped database are no longer
 * backed up: restoring an inconsistent copy could keep the database from
 * starting before the dump is imported. Returns the databases added.
 */
export function addDatabaseActions(
  manifest: ServiceManifest,
  compose: ComposeSummary,
  directory: string,
): ComposeDatabase[] {
  const added = compose.databases.filter((item) => isSupported(item) && !hasDatabaseAction(manifest, item))
  if (!added.length) return added
  const actions = manifest.actions ??= {}
  const before = (actions.backup ??= {}).before ??= []
  const after = (actions.restore ??= {}).after ??= []
  for (const database of added) {
    const start = prologue(manifest, database)
    if (database.kind === 'redis') {
      before.push({
        name: actionName('backup', database),
        script: `${start}"\${compose[@]}" exec -T "$service" sh -c "$engine_script" </dev/null\n`,
        timeout: 600, required: false, run_as: 'root',
      })
      continue
    }
    const dump = `dump_dir=${quote(`./${DUMP_ROOT}/${database.service}`)}
data_dirs=${quote(database.paths.map(({ path }) => path).join('\n'))}
`
    const common = { timeout: 3600, required: true, run_as: 'root' }
    before.push({ name: actionName('backup', database), script: `${start}${dump}${body(backupScript)}\n`, ...common })
    after.push({ name: actionName('restore', database), script: `${start}${dump}${body(restoreScript)}\n`, ...common })
  }
  const dumped = added.filter(({ kind }) => kind !== 'redis')
  if (!dumped.length) return added

  const sources = manifest.sources ??= { paths: [], volumes: [] }
  const volumes = dumped.flatMap((database) => database.volumes)
  sources.volumes = sources.volumes.filter((source) => !volumes.some((volume) => !volume.data && isVolume(source, volume)))
  for (const source of sources.volumes) {
    const volume = volumes.find((item) => isVolume(source, item))
    if (volume) source.exclude = [...new Set([...(source.exclude ?? []), ...volumeExcludes(volume.key, dumped)])]
  }
  const raw = dumped.flatMap((database) => database.paths.map(({ path }) => servicePath(path, directory)))
  sources.paths = sources.paths.filter((source) => !raw.includes(servicePath(source.path, directory)))
  for (const source of sources.paths) {
    const exclude = databaseExcludes(source.path, directory, dumped)
    if (exclude.length) source.exclude = [...new Set([...(source.exclude ?? []), ...exclude])]
  }
  const target = servicePath(DUMP_ROOT, directory)
  if (!sources.paths.some((source) => pathsOverlap(servicePath(source.path, directory), target))) {
    const ids = new Set([...sources.paths, ...sources.volumes].map(({ id }) => id))
    let id = 'database-dumps'
    for (let n = 2; ids.has(id); n += 1) id = `database-dumps-${n}`
    // Not required: "backupctl validate" runs before the first dump exists.
    // The required dump action already fails the backup without it.
    sources.paths.push({ id, path: DUMP_ROOT, required: false })
  }
  return added
}
