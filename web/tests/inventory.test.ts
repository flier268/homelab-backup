import { describe, expect, it } from 'vitest'
import {
  buildPathSources,
  groupPathSources,
  INVENTORY_COMMAND,
  parseInventory,
} from '../src/domain/inventory'
import type {
  InventoryChoice,
  InventoryEntry,
  SourceGroup,
} from '../src/domain/types'

const header = JSON.stringify({
  format: 'homelab-backup-inventory',
  version: 1,
  root: '.',
})

describe('parseInventory', () => {
  it('uses the backupctl subcommand, which needs no python3 or root', () => {
    expect(INVENTORY_COMMAND).toBe('backupctl inventory')
  })

  it('accepts output of the former python3 command and the Go subcommand alike', () => {
    const source = [
      '{"format": "homelab-backup-inventory", "version": 1, "root": "."}',
      '{"path": "a", "type": "directory"}',
      '{"path": "a/tab\\there", "type": "file"}',
      '{"path": "link", "type": "symlink"}',
    ].join('\n')
    expect(parseInventory(source).map((entry) => entry.path)).toEqual([
      'a',
      'a/tab\there',
      'link',
    ])
  })

  it('parses versioned JSON Lines and preserves escaped special names', () => {
    const source = [
      header,
      JSON.stringify({ path: 'data', type: 'directory' }),
      JSON.stringify({ path: 'data/世界 name\tline\nbreak.txt', type: 'file' }),
      JSON.stringify({ path: 'current', type: 'symlink' }),
    ].join('\n')

    expect(parseInventory(source)).toEqual([
      { path: 'data', type: 'directory' },
      { path: 'data/世界 name\tline\nbreak.txt', type: 'file' },
      { path: 'current', type: 'symlink' },
    ])
  })

  it.each(['/etc/passwd', '../secret', 'data/../secret', './data'])(
    'rejects unsafe path %s',
    (path) => {
      const source = [
        header,
        JSON.stringify({ path, type: 'file' }),
      ].join('\n')
      expect(() => parseInventory(source)).toThrow(/不安全路徑/)
    },
  )

  it('rejects duplicate paths', () => {
    const line = JSON.stringify({ path: 'data/file', type: 'file' })
    expect(() => parseInventory([header, line, line].join('\n')))
      .toThrow(/路徑重複/)
  })
})

describe('buildPathSources', () => {
  it('creates deterministic include and exclude patterns by group', () => {
    const entries: InventoryEntry[] = [
      { path: 'data', type: 'directory' },
      { path: 'data/world', type: 'directory' },
      { path: 'data/server.properties', type: 'file' },
      { path: 'data/cache', type: 'directory' },
    ]
    const groups: SourceGroup[] = [{
      key: 'world-group',
      id: 'world',
      root: 'data',
      required: true,
    }]
    const choices: Record<string, InventoryChoice> = {
      'data/world': { state: 'include', groupKey: 'world-group' },
      'data/server.properties': { state: 'include', groupKey: 'world-group' },
      'data/cache': { state: 'exclude', groupKey: 'world-group' },
    }

    expect(buildPathSources(groups, entries, choices)).toEqual([{
      id: 'world',
      path: 'data',
      required: true,
      include: ['server.properties', 'world/**'],
      exclude: ['cache/**'],
    }])
  })

  it('uses a selected group root to mean backup everything below it', () => {
    const entries: InventoryEntry[] = [
      { path: 'data', type: 'directory' },
      { path: 'data/cache', type: 'directory' },
    ]
    const groups: SourceGroup[] = [{
      key: 'data-group',
      id: 'data',
      root: 'data',
      required: true,
    }]
    const choices: Record<string, InventoryChoice> = {
      data: { state: 'include', groupKey: 'data-group' },
      'data/cache': { state: 'exclude', groupKey: 'data-group' },
    }

    expect(buildPathSources(groups, entries, choices)).toEqual([{
      id: 'data',
      path: 'data',
      required: true,
      exclude: ['cache/**'],
    }])
  })
})

describe('inventory and path sources', () => {
  it('projects direct edits into the inventory and keeps rules the listing cannot represent', () => {
    const entries: InventoryEntry[] = [
      { path: 'data', type: 'directory' },
      { path: 'data/world', type: 'directory' },
      { path: 'data/cache', type: 'directory' },
    ]
    const sources = [{
      id: 'world', path: 'data', required: false,
      include: ['logs/*.txt', 'world/**'], exclude: ['cache/**'],
    }]
    const { groups, choices } = groupPathSources(sources, entries)
    expect(choices['data/world']).toEqual({ state: 'include', groupKey: groups[0].key })
    expect(choices['data/cache']).toEqual({ state: 'exclude', groupKey: groups[0].key })
    expect(buildPathSources(groups, entries, choices)).toEqual(sources)
    choices['data/cache'] = { state: 'unassigned' }
    expect(buildPathSources(groups, entries, choices)).toEqual([{
      id: 'world', path: 'data', required: false, include: ['logs/*.txt', 'world/**'],
    }])
  })

  it('backs up Compose files exactly and relies on automatic backup.yaml metadata', () => {
    const entries: InventoryEntry[] = [
      { path: 'backup.yaml', type: 'file' },
      { path: 'compose.yaml', type: 'file' },
      { path: 'compose.override.yml', type: 'file' },
    ]
    const groups = [{ key: 'config', id: 'config', root: '.', required: true }]
    const choices = Object.fromEntries(entries.map(({ path }) => [
      path, { state: 'include' as const, groupKey: 'config' },
    ]))
    expect(buildPathSources(groups, entries, choices, { controls: entries.map((entry) => entry.path) })).toEqual([
      { id: 'config', path: 'compose.yaml', required: true },
      { id: 'config-2', path: 'compose.override.yml', required: true },
    ])
  })
})
