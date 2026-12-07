import { spawnSync } from 'node:child_process'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import type { ComposeSummary } from '../src/api/types'
import { manifestFromCompose, missingComposeSources } from '../src/domain/compose'
import { addDatabaseActions, includeRawFiles } from '../src/domain/databases'
import type { EditorDocument, ServiceManifest } from '../src/domain/types'
import { validateDocument } from '../src/domain/validation'
import { parseEditorDocument, serializeEditorDocument } from '../src/domain/yaml'

const DIR = '/srv/stacks/shop'

function summary(patch: Partial<ComposeSummary> = {}): ComposeSummary {
  return {
    files: ["it's.yaml", 'b.yaml'], env_file: '.env', services: [], volumes: [], paths: [], skipped: [], error: '',
    databases: [{ service: 'db', kind: 'postgres', volumes: [{ key: 'pg' }], paths: [] }], ...patch,
  }
}

describe('database actions', () => {
  it('writes valid actions for every kind that survive YAML', () => {
    const databases = ['postgres', 'mysql', 'mariadb', 'mongodb', 'mssql', 'redis', '']
      .map((kind) => ({ service: `s-${kind}`, kind, volumes: [], paths: [] }))
    const value = manifestFromCompose('shop', DIR, summary({ databases }))
    const document: EditorDocument = { kind: 'service', value }
    expect(value.consistency!.mode).toBe('live')
    expect(value.actions!.backup!.before).toHaveLength(6)
    expect(value.actions!.restore!.after).toHaveLength(5)
    expect(validateDocument(document, DIR)).toEqual([])
    expect(parseEditorDocument(serializeEditorDocument(document)).value).toEqual(value)
    for (const { script } of [...value.actions!.backup!.before!, ...value.actions!.restore!.after!]) {
      expect(spawnSync('/bin/bash', ['-n', '-c', script!]).status).toBe(0)
    }
  })

  it('backs up raw files only for databases without a dump', () => {
    const compose = summary({
      paths: [{ path: 'data', file: false, services: ['web'] }, { path: 'redis/redis.conf', file: true, services: ['redis'] }],
      databases: [
        { service: 'db', kind: 'postgres', volumes: [{ key: 'pg' }], paths: [{ path: 'data/pg', file: false, services: ['db'] }] },
        { service: 'db2', kind: 'mysql', volumes: [], paths: [{ path: 'redis', file: false, services: ['db2'] }] },
      ],
    })
    const fresh = manifestFromCompose('shop', DIR, compose)
    expect(fresh.sources!.volumes).toEqual([])
    expect(fresh.sources!.paths.find(({ path }) => path === 'data')!.exclude).toEqual(['/pg/**'])
    expect(fresh.sources!.paths.map(({ path }) => path)).toEqual(["it's.yaml", 'b.yaml', '.env', 'data', 'backup-dumps'])
    expect(missingComposeSources(fresh, compose, DIR)).toEqual({ paths: [], volumes: [] })

    // An existing manifest keeps its raw sources until the actions are added.
    const old: ServiceManifest = {
      version: 1, service: 'shop', schedule: { cron: '0 3 * * *' }, retention: { keep_last: 1 },
      compose: { files: ['compose.yaml'] }, consistency: { mode: 'stop' },
    }
    old.sources = missingComposeSources(old, compose, DIR)
    expect(old.sources.paths.map(({ path }) => path)).toEqual(['compose.yaml', 'data', 'redis'])
    expect(old.sources.volumes).toMatchObject([{ compose_volume: 'pg' }])
    expect(addDatabaseActions(old, compose, DIR)).toHaveLength(2)
    expect(addDatabaseActions(old, compose, DIR)).toHaveLength(0)
    expect(old.consistency!.mode).toBe('stop')
    const removed = structuredClone(old)
    removed.actions = {}
    expect(includeRawFiles(removed, compose, DIR)).toBe(1)
    expect(removed.sources!.paths[1]).not.toHaveProperty('exclude')
    expect(old.sources.volumes).toEqual([])
    expect(old.sources.paths).toMatchObject([{ path: 'compose.yaml' }, { path: 'data', exclude: ['/pg/**'] }, { path: 'backup-dumps' }])
  })
})

describe('shared database storage', () => {
  it('keeps the other files of a shared volume and skips a shared data directory', () => {
    const value = manifestFromCompose('shop', DIR, summary({
      volumes: [{ key: 'shared' }], paths: [{ path: 'db', file: false, services: ['copy'] }],
      databases: [{ service: 'db', kind: 'postgres', volumes: [{ key: 'shared', data: 'pg' }], paths: [{ path: 'db', file: false, services: ['db'] }] }],
    }))
    expect(value.sources!.volumes).toMatchObject([{ compose_volume: 'shared', exclude: ['/pg/**'] }])
    expect(value.sources!.paths.map(({ path }) => path)).not.toContain('db')
  })
})

describe('database scripts', () => {
  let root: string
  const run = (operation: 'backup' | 'restore', list: string, fail = '') => {
    const { actions } = manifestFromCompose('shop', DIR, summary())
    const { script } = operation === 'backup' ? actions!.backup!.before![0] : actions!.restore!.after![0]
    // Only the fake docker is on PATH, never a real one.
    return spawnSync('/bin/bash', ['-euo', 'pipefail', '-c', script!], {
      cwd: root, encoding: 'utf8', input: 'not for the database',
      // Node's stdin is a socket; Debian's bash takes that for rshd and reads bash.bashrc unless it is a nested shell.
      env: { SHLVL: '1', PATH: `${join(root, 'bin')}:/usr/bin:/bin`, LOG: join(root, 'log'), LIST: list, FAIL: fail },
    })
  }
  const log = () => readFileSync(join(root, 'log'), 'utf8')

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'databases-'))
    mkdirSync(join(root, 'bin'))
    writeFileSync(join(root, 'bin/docker'), `#!/bin/bash
while [ "$1" != exec ] && [ "$1" != up ]; do printf '[%s]' "$1" >>"$LOG"; shift; done
if [ "$1" = up ]; then echo " $*" >>"$LOG"; exit; fi
shift 7
echo " $* stdin=$(cat)" >>"$LOG"
if [ -n "$FAIL" ] && [ "$2" = "$FAIL" ]; then echo partial; exit 1; fi
case "$1" in list) printf "$LIST" ;; dump) echo "data of $2" ;; esac
`)
    chmodSync(join(root, 'bin/docker'), 0o755)
  })
  afterEach(() => rmSync(root, { recursive: true }))

  it('dumps every file and restores them in order', () => {
    expect(run('backup', 'globals.sql\\napp.dump\\n')).toMatchObject({ status: 0, stderr: '' })
    const dumps = join(root, 'backup-dumps/db')
    expect(readdirSync(dumps).sort()).toEqual(['app.dump', 'files', 'globals.sql', 'owners'])
    expect(statSync(join(dumps, 'app.dump')).mode & 0o777).toBe(0o600)
    expect(log()).toContain('[--env-file][.env][-f][it\'s.yaml][-f][b.yaml] dump app.dump stdin=\n')
    writeFileSync(join(root, 'log'), '')
    expect(run('restore', '')).toMatchObject({ status: 0, stderr: '' })
    expect(log().replace(/^\[.*\]/gm, '').trimEnd().split('\n')).toEqual([
      ' up -d --no-deps db', ' wait stdin=', ' restore globals.sql stdin=data of globals.sql', ' restore app.dump stdin=data of app.dump',
    ])
    expect(run('restore', '', 'globals.sql').status).not.toBe(0)
  })

  it('keeps the previous dump when a new one fails', () => {
    run('backup', 'app.dump\\n')
    for (const [list, fail] of [['app.dump\\nnew.dump\\n', 'new.dump'], ['../x\\n', ''], ['', '']]) {
      expect(run('backup', list, fail).status).not.toBe(0)
      expect(readdirSync(join(root, 'backup-dumps'))).toEqual(['db'])
      expect(readFileSync(join(root, 'backup-dumps/db/files'), 'utf8')).toBe('app.dump\n')
    }
  })

  it('does not touch the database without a complete dump', () => {
    expect(run('restore', '').status).not.toBe(0)
    expect(existsSync(join(root, 'log'))).toBe(false)
  })
})
