// @vitest-environment happy-dom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { FileDoc, HealthchecksStatus, WebhookStatus } from '../src/api/types'
import GlobalConfigEditor from '../src/components/global/GlobalConfigEditor.vue'
import NotificationsView from '../src/components/notifications/NotificationsView.vue'
import { useEditorWorkspace } from '../src/composables/useEditorWorkspace'
import { useFileSave } from '../src/composables/useFileSave'
import { ApiError } from '../src/api/client'
import type { GlobalConfig } from '../src/domain/types'
import { installFakeApi } from './helpers/fakeApi'

let wrapper: VueWrapper | undefined

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
})

function status(name: string, overrides: Partial<WebhookStatus> = {}): WebhookStatus {
  return {
    name, type: 'discord', min_level: 'warning', events: [], enabled: true, version: `v-${name}`,
    url_file: {
      field: 'url_file', path: `/etc/homelab-backup/webhook-${name}.url`, exists: true, version: 'f1',
      modified_at: null, error: null,
    },
    ...overrides,
  }
}

function healthchecks(path: string | null, version = 'h1'): HealthchecksStatus {
  return {
    version,
    url_file: { field: 'notify_url_file', path, exists: path !== null, version: 'f', modified_at: null, error: null },
  }
}

async function open(
  webhooks: WebhookStatus[], handlers: Parameters<typeof installFakeApi>[0] = {}, hc: HealthchecksStatus | null = null,
) {
  const api = installFakeApi({
    'GET /api/notifications': () => ({ status: 200, body: { config_error: null, healthchecks: hc, webhooks } }),
    ...handlers,
  })
  wrapper = mount(NotificationsView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
  await flushPromises()
  return api
}

function button(text: string) {
  const found = wrapper!.findAll('button').filter((b) => b.text() === text)
  if (!found.length) throw new Error(`no button ${text}`)
  return found[0]
}

const field = (label: string) => wrapper!.find(`input[aria-label="${label}"]`)
const writes = <T extends { method: string }>(requests: T[]) => requests.filter((r) => r.method !== 'GET')

describe('the webhook form', () => {
  it('tests an unsaved webhook, then saves the same content in one request', async () => {
    const { requests } = await open([status('discord')], {
      'POST /api/notifications/test': () => ({ status: 200, body: { ok: true, error: null } }),
      'POST /api/notifications/webhooks': () => ({ status: 200, body: { name: 'discord-2', version: 'v' } }),
    })
    await button('新增通知').trigger('click')
    expect(button('傳送測試通知').attributes('disabled')).toBeDefined()
    expect(button('儲存').attributes('disabled')).toBeDefined()
    await field('Webhook 網址').setValue('https://discord.example/hook')
    await button('傳送測試通知').trigger('click')
    await flushPromises()

    const webhook = {
      name: 'discord-2', type: 'discord', url_file: '/etc/homelab-backup/webhook-discord-2.url', min_level: 'warning',
    }
    const content = { webhook, url: 'https://discord.example/hook', headers: '' }
    expect(writes(requests)).toMatchObject([{ path: '/api/notifications/test', body: { ...content, saved: '' } }])
    expect(wrapper!.text()).toContain('目前的內容已測試')

    await wrapper!.find('form').trigger('submit')
    await flushPromises()
    expect(writes(requests)[1]).toMatchObject({ method: 'POST', path: '/api/notifications/webhooks', body: content })
    expect(wrapper!.find('.webhook-form').exists()).toBe(false)
  })

  it('edits with the saved URL and sends the version of that webhook only', async () => {
    const { requests } = await open([status('ops')], {
      'POST /api/notifications/test': () => ({ status: 200, body: { ok: false, error: 'HTTP status 404' } }),
      'PUT /api/notifications/webhooks/ops': () => ({ status: 412, body: { error: 'changed' } }),
    })
    await button('編輯').trigger('click')
    await field('名稱').setValue('renamed')
    await button('傳送測試通知').trigger('click')
    await flushPromises()
    expect(writes(requests)[0]).toMatchObject({
      body: { url: '', saved: 'ops', webhook: { name: 'renamed', url_file: '/etc/homelab-backup/webhook-ops.url' } },
    })
    expect(wrapper!.text()).toContain('HTTP status 404')

    await wrapper!.find('form').trigger('submit')
    await flushPromises()
    expect(writes(requests)[1]).toMatchObject({ method: 'PUT', headers: { 'If-Match': '"v-ops"' } })
    expect(wrapper!.text()).toContain('沒有寫入任何內容')
    // The form keeps what was entered.
    expect((field('名稱').element as HTMLInputElement).value).toBe('renamed')
  })

  it('asks for the URL again when its file or headers change', async () => {
    await open([status('ops')])
    await button('編輯').trigger('click')
    expect(button('儲存').attributes('disabled')).toBeUndefined()
    await wrapper!.find('textarea[aria-label="HTTP 標頭"]').setValue('X-Key: k')
    expect(button('儲存').attributes('disabled')).toBeDefined()
    await wrapper!.find('textarea[aria-label="HTTP 標頭"]').setValue('')
    await field('網址檔路徑').setValue('/etc/other.url')
    expect(button('儲存').attributes('disabled')).toBeDefined()
    await field('Webhook 網址').setValue('https://discord.example/hook')
    expect(button('儲存').attributes('disabled')).toBeUndefined()
  })

  it('closes the form when its webhook is gone after a reload', async () => {
    const webhooks = [status('ops')]
    await open(webhooks)
    await button('編輯').trigger('click')
    webhooks.pop()
    await button('重新整理').trigger('click')
    await flushPromises()
    expect(wrapper!.find('.webhook-form').exists()).toBe(false)
    expect(button('新增通知').attributes('disabled')).toBeUndefined()
  })

  it('disables a webhook without touching its URL', async () => {
    const { requests } = await open([status('ops', { events: ['unit.failed'] })], {
      'PUT /api/notifications/webhooks/ops': () => ({ status: 200, body: { name: 'ops', version: 'v2' } }),
    })
    await button('停用').trigger('click')
    await flushPromises()
    expect(writes(requests)[0]).toMatchObject({
      headers: { 'If-Match': '"v-ops"' }, body: { url: '', webhook: { enabled: false, events: ['unit.failed'] } },
    })
  })
})

describe('healthchecks', () => {
  const PING = 'https://hc-ping.com/uuid'

  it('tests the entered URL, then saves it with the default file', async () => {
    const { requests } = await open([], {
      'POST /api/notifications/healthchecks/test': () => ({ status: 200, body: { ok: true, error: null } }),
      'PUT /api/notifications/healthchecks': () => ({ status: 200, body: { version: 'h2' } }),
    }, healthchecks(null))
    await button('設定').trigger('click')
    expect(button('儲存').attributes('disabled')).toBeDefined()
    await field('Ping 網址').setValue('https://discord.com/api/webhooks/x')
    expect(wrapper!.text()).toContain('不是 healthchecks 的 ping 網址')
    await field('Ping 網址').setValue(PING)
    await button('傳送測試').trigger('click')
    await flushPromises()
    expect(wrapper!.text()).toContain('這個網址已測試')
    await wrapper!.find('.healthchecks-card form').trigger('submit')
    await flushPromises()
    expect(writes(requests)).toMatchObject([
      { path: '/api/notifications/healthchecks/test', body: { url: PING } },
      {
        method: 'PUT', headers: { 'If-Match': '"h1"' },
        body: { url: PING, url_file: '/etc/homelab-backup/notify-url' },
      },
    ])
    expect(wrapper!.find('.healthchecks-card form').exists()).toBe(false)
  })

  it('keeps the form when another tab changed the setting, and tests the saved URL', async () => {
    const { requests } = await open([], {
      'POST /api/notifications/healthchecks/test': () => ({ status: 200, body: { ok: true, error: null } }),
      'PUT /api/notifications/healthchecks': () => ({ status: 412, body: { error: 'changed' } }),
    }, healthchecks('/etc/x'))
    await button('傳送測試').trigger('click')
    await flushPromises()
    expect(writes(requests)[0].body).toEqual({ url: '' })
    await button('更換網址').trigger('click')
    await field('Ping 網址').setValue(PING)
    await wrapper!.find('.healthchecks-card form').trigger('submit')
    await flushPromises()
    expect(wrapper!.text()).toContain('沒有寫入任何內容')
    expect((field('Ping 網址').element as HTMLInputElement).value).toBe(PING)
  })
})

describe('config.yaml changed elsewhere while the editor has a draft', () => {
  const text = (host: string, lock: string, hooks: string[]) =>
    `# note\nversion: 1\nhost_id: ${host}\nrepository: /r\nalert:\n  max_lock_age: ${lock}\n`
    + (hooks.length ? `  webhooks:\n${hooks.map((n) => `    - name: ${n}\n      type: slack\n      url_file: /etc/${n}.url\n`).join('')}` : '')
  const doc = (content: string, etag: string): FileDoc => ({ path: '/etc/homelab-backup/config.yaml', exists: true, content, etag })

  function draft() {
    const workspace = useEditorWorkspace()
    workspace.loadFromServer({ kind: 'global' }, doc(text('a', '13h', ['old']), 'e1'))
    return { workspace, value: () => workspace.document.value.value as GlobalConfig }
  }

  it('keeps the new webhook and the other tab\'s setting next to the draft', async () => {
    const { workspace, value } = draft()
    value().repository = '/mine'
    const theirs = doc(text('b', '13h', ['old', 'new']), 'e2')
    const save = vi.fn()
      .mockRejectedValueOnce(new ApiError(412, 'changed'))
      .mockImplementationOnce(async (_t: unknown, content: string) => doc(content, 'e3'))
    const s = useFileSave(workspace.source, workspace.yaml, {
      save, load: async () => theirs, merge: workspace.mergeFromServer,
    })
    expect(await s.save()).toBe(false)
    await s.rebase()
    expect(s.conflicts.value).toEqual([])
    expect(value()).toMatchObject({ host_id: 'b', repository: '/mine' })
    expect(value().alert?.webhooks?.map((h) => h.name)).toEqual(['old', 'new'])
    expect(workspace.dirty.value).toBe(true)
    expect(await s.save()).toBe(true)
    expect(save.mock.calls[1][2]).toBe('e2')
    expect(save.mock.calls[1][1]).toContain('name: new')
  })

  it('reports a field both sides changed and keeps the draft until confirmed', () => {
    const { workspace, value } = draft()
    value().alert!.max_lock_age = '20h'
    const theirs = doc(text('a', '15h', []), 'e2')
    expect(workspace.mergeFromServer(theirs, true)).toEqual(['alert.max_lock_age'])
    expect(workspace.source.value?.etag).toBe('e1')
    expect(workspace.mergeFromServer(theirs)).toEqual(['alert.max_lock_age'])
    expect(value().alert).toEqual({ max_lock_age: '20h' })
    expect(workspace.source.value?.etag).toBe('e2')
  })

  it('takes over healthchecks set on the notifications page', () => {
    const { workspace, value } = draft()
    value().repository = '/mine'
    const theirs = doc(text('a', '13h', []) + '  notify_url_file: /etc/homelab-backup/notify-url\n', 'e2')
    expect(workspace.mergeFromServer(theirs)).toEqual([])
    expect(value()).toMatchObject({ repository: '/mine', alert: { notify_url_file: '/etc/homelab-backup/notify-url' } })
  })

  it('is clean after taking over a change without a draft', () => {
    const { workspace } = draft()
    expect(workspace.mergeFromServer(doc(text('a', '13h', []), 'e2'), true)).toEqual([])
    expect(workspace.dirty.value).toBe(false)
  })

  it('lists server webhooks read-only and survives a replaced document', async () => {
    const { value } = draft()
    wrapper = mount(GlobalConfigEditor, { props: { modelValue: value(), server: true }, global: { plugins: [ElementPlus] } })
    expect(wrapper.text()).toContain('old')
    expect(wrapper.find('.webhook-editor').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('新增 webhook')
    await wrapper.setProps({ modelValue: { version: 1, host_id: 'c', repository: '/r' } })
    expect(wrapper.text()).toContain('尚未設定 webhook')
  })
})
