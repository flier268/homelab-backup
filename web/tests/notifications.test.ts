import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  createWebhook,
  NOTIFICATION_EVENTS,
  receivedEvents,
  WEBHOOK_TYPES,
} from '../src/domain/notifications'
import { parseEditorDocument, serializeEditorDocument } from '../src/domain/yaml'
import { validateDocument } from '../src/domain/validation'
import type { GlobalConfig } from '../src/domain/types'

const fixture = readFileSync(new URL('./fixtures/config.yaml', import.meta.url), 'utf8')

describe('alert and webhooks in the global config', () => {
  it('parses and round-trips the documented alert section', () => {
    const parsed = parseEditorDocument(fixture)
    expect(parsed.kind).toBe('global')
    const config = parsed.value as GlobalConfig
    expect(config.alert?.max_success_age).toBe('36h')
    expect(config.alert?.webhooks?.map((h) => h.name)).toEqual(['ops-discord', 'teams-errors', 'custom-hook'])
    const again = parseEditorDocument(serializeEditorDocument(parsed)).value as GlobalConfig
    expect(again.alert).toEqual(config.alert)
  })

  it('drops webhook defaults and empty alert fields when saving', () => {
    const value: GlobalConfig = {
      version: 1,
      host_id: 'h',
      repository: '/r',
      alert: {
        max_success_age: '',
        webhooks: [{ name: 'a', type: 'slack', url_file: '/etc/a.url', min_level: 'info', events: [], enabled: true }],
      },
    }
    const text = serializeEditorDocument({ kind: 'global', value })
    expect(text).toContain('webhooks:')
    expect(text).not.toContain('enabled')
    expect(text).not.toContain('events')
    expect(text).not.toContain('max_success_age')
    const empty = serializeEditorDocument({ kind: 'global', value: { ...value, alert: { webhooks: [] } } })
    expect(empty).not.toContain('alert')
  })

  it('drops the retired renotify_after and rejects unknown webhook fields', () => {
    const parsed = parseEditorDocument('version: 1\nhost_id: h\nrepository: /r\nalert:\n  renotify_after: 24h\n')
    expect((parsed.value as GlobalConfig).alert).toEqual({})
    expect(() => parseEditorDocument(
      'version: 1\nhost_id: h\nrepository: /r\nalert:\n  webhooks:\n    - name: a\n      color: red\n',
    )).toThrow(/alert\.webhooks\[0\] 不支援的欄位：color/)
  })

  it('validates names, types, paths and events', () => {
    const base = { version: 1 as const, host_id: 'h', repository: '/r' }
    const issues = (webhooks: NonNullable<GlobalConfig['alert']>['webhooks']) =>
      validateDocument({ kind: 'global', value: { ...base, alert: { webhooks } } })
        .filter((i) => i.path.startsWith('alert.webhooks'))
        .map((i) => i.path)
    expect(issues([{ name: 'ok', type: 'discord', url_file: '/etc/x.url' }])).toEqual([])
    expect(issues([
      { name: 'bad name', type: 'discord', url_file: '/etc/x.url' },
      { name: 'dup', type: 'discord', url_file: 'relative' },
      { name: 'dup', type: 'discord', url_file: '/etc/y.url', events: ['nope'] },
      { name: 'Off', type: 'discord', url_file: '/etc/z.url' },
    ])).toEqual([
      'alert.webhooks[0].name',
      'alert.webhooks[1].url_file',
      'alert.webhooks[2].name',
      'alert.webhooks[2].events',
      'alert.webhooks[3].name',
    ])
  })

  it('filters events by level and by the event list', () => {
    expect(receivedEvents('error', undefined)).toEqual(['backup.failed', 'maintenance.failed', 'check.failed', 'unit.failed'])
    expect(receivedEvents(undefined, [])).toContain('status.alert')
    expect(receivedEvents(undefined, [])).not.toContain('backup.success')
    expect(receivedEvents('info', ['backup.success', 'unit.failed'])).toEqual(['backup.success', 'unit.failed'])
  })

  it('names new webhooks uniquely and lists the backend types and events', () => {
    const first = createWebhook([])
    expect(first).toMatchObject({ name: 'webhook-1', url_file: '/etc/homelab-backup/webhook-webhook-1.url' })
    expect(createWebhook([first]).name).toBe('webhook-2')
    expect(WEBHOOK_TYPES.map((t) => t.value)).toEqual([
      'discord', 'slack', 'teams', 'telegram', 'ntfy', 'gotify', 'generic', 'cloudevents', 'custom',
    ])
    expect(NOTIFICATION_EVENTS.map((e) => e.name).sort()).toEqual([
      'backup.failed', 'backup.success', 'check.failed', 'check.success', 'maintenance.failed',
      'maintenance.success', 'status.alert', 'status.ok', 'unit.failed',
    ])
  })

  it('keeps custom fields only for custom webhooks and validates them', () => {
    const value: GlobalConfig = {
      version: 1,
      host_id: 'h',
      repository: '/r',
      alert: {
        webhooks: [
          { name: 'a', type: 'custom', url_file: '/etc/a.url', method: 'PUT', content_type: '', body: '{"t": {{json .title}}}' },
          { name: 'b', type: 'discord', url_file: '/etc/b.url', method: 'POST', body: 'left over' },
        ],
      },
    }
    const text = serializeEditorDocument({ kind: 'global', value })
    const hooks = (parseEditorDocument(text).value as GlobalConfig).alert!.webhooks!
    expect(hooks[0]).toMatchObject({ method: 'PUT', body: '{"t": {{json .title}}}' })
    expect(hooks[0]).not.toHaveProperty('content_type')
    expect(hooks[1]).not.toHaveProperty('body')
    expect(hooks[1]).not.toHaveProperty('method')

    const issues = validateDocument({
      kind: 'global',
      value: {
        ...value,
        alert: {
          webhooks: [
            { name: 'g', type: 'custom', url_file: '/etc/g.url', method: 'GET', body: 'x' },
            { name: 'u', type: 'custom', url_file: '/etc/u.url', body: '{{.title}' },
          ],
        },
      },
    }).map((i) => i.path)
    expect(issues).toEqual(['alert.webhooks[0].body', 'alert.webhooks[1].body'])
  })
})
