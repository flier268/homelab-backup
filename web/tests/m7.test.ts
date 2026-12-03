// @vitest-environment happy-dom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, configureClient } from '../src/api/client'
import type { DownloadedRestore, Snapshot, TaskInfo } from '../src/api/types'
import DashboardView from '../src/components/dashboard/DashboardView.vue'
import RestoresView from '../src/components/restores/RestoresView.vue'
import SnapshotsView from '../src/components/snapshots/SnapshotsView.vue'
import { parseHash } from '../src/composables/useHashNavigation'
import {
  confirmMatches,
  destructiveArgv,
  destructiveFailure,
  restoreApplyRequest,
  restoreCleanRequest,
  snapshotDeleteRequest,
  startDestructiveTask,
} from '../src/domain/destructive'
import { groupRestores, loadUnitLog, restoreTarget, unitLogError } from '../src/domain/restores'
import { kindLabel } from '../src/domain/tasks'
import { dashboardFixture, signedInApi } from './helpers/fakeApi'

let wrapper: VueWrapper | undefined

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
  document.body.innerHTML = ''
  window.location.hash = ''
})

const ID = '20261203T120000-0123abcd'
const c = { confirm: '  nextcloud ', adminPassword: 'pw' }

function taskInfo(overrides: Partial<TaskInfo> = {}): TaskInfo {
  return {
    id: ID, kind: 'snapshot-delete', services: ['nextcloud'], created_at: '2026-12-03T12:00:00Z', argv: [],
    status: 'starting', started_at: null, finished_at: null, exit_code: null, cancel_requested: false, ...overrides,
  }
}

function restore(service: string, id: string): DownloadedRestore {
  return { service, id, path: `/var/restore/${service}/${id}`, created_at: '2026-12-03T10:00:00Z' }
}

function button(text: string): HTMLButtonElement {
  const found = [...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === text)
  if (!found.length) throw new Error(`no button ${text}`)
  return found[found.length - 1] as HTMLButtonElement
}

async function fill(label: string, value: string): Promise<void> {
  const input = document.body.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)
  if (!input) throw new Error(`no input ${label}`)
  input.value = value
  input.dispatchEvent(new Event('input'))
  await flushPromises()
}

describe('destructive requests', () => {
  it('match the confirmation word exactly after trimming', () => {
    expect(confirmMatches(' nextcloud\n', 'nextcloud')).toBe(true)
    expect(confirmMatches('Nextcloud', 'nextcloud')).toBe(false)
    expect(confirmMatches('next', 'nextcloud')).toBe(false)
    expect(confirmMatches('', '')).toBe(false)
    expect(confirmMatches('delete', 'delete')).toBe(true)
  })

  it('build the three request bodies and their commands', () => {
    const apply = restoreApplyRequest('nextcloud', '20261203-100000-000000001', true, c)
    expect(apply).toEqual({
      kind: 'restore-apply', services: ['nextcloud'], restore_id: '20261203-100000-000000001', start: true,
      confirm: 'nextcloud', admin_password: 'pw',
    })
    expect(destructiveArgv(apply, '/r/nextcloud/x').join(' ')).toBe('restore apply nextcloud /r/nextcloud/x --yes --start')

    const del = snapshotDeleteRequest('nextcloud', 'abcdef0123456789', false, c)
    expect(del).toEqual({
      kind: 'snapshot-delete', services: ['nextcloud'], snapshot: 'abcdef0123456789', prune: false,
      confirm: 'nextcloud', admin_password: 'pw',
    })
    expect(destructiveArgv(snapshotDeleteRequest('nextcloud', 'abcdef0123456789', true, c)).join(' ')).toBe('snapshots delete nextcloud abcdef0123456789 --yes --prune')

    const one = restoreCleanRequest([restoreTarget(restore('gitea', 'R1'))], { confirm: 'delete', adminPassword: 'pw' })
    expect(one).toEqual({ kind: 'restore-clean', targets: ['gitea/R1'], confirm: 'delete', admin_password: 'pw' })
    expect(destructiveArgv(one).join(' ')).toBe('restore clean gitea/R1 --yes')
    const all = restoreCleanRequest(null, { confirm: 'delete', adminPassword: 'pw' })
    expect(all.kind === 'restore-clean' && all.targets).toEqual(['all'])
    expect(destructiveArgv(all).join(' ')).toBe('restore clean --all --yes')
  })

  it('post the body unchanged and open the task page', async () => {
    const { requests } = signedInApi({ 'POST /api/tasks': () => ({ status: 201, body: taskInfo() }) })
    const body = snapshotDeleteRequest('nextcloud', 'abcdef01', true, c)
    await startDestructiveTask(body)
    expect(requests.at(-1)!.body).toEqual(body)
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('map API errors to dialog messages', () => {
    expect(destructiveFailure(new ApiError(403, 'wrong password'))).toEqual({ message: '管理員密碼錯誤，請重新輸入', clearPassword: true })
    expect(destructiveFailure(new ApiError(429, 'too many', 37)).message).toContain('37 秒')
    expect(destructiveFailure(new ApiError(429, 'too many wrong passwords')).message).toContain('too many wrong passwords')
    expect(destructiveFailure(new ApiError(422, 'type "x" to confirm')).message).toContain('type "x" to confirm')
    expect(destructiveFailure(new ApiError(409, 'task T is still running'))).toEqual({ message: '目前無法執行：task T is still running', clearPassword: false })
    expect(destructiveFailure(new ApiError(400, 'bad')).message).toContain('bad')
    expect(destructiveFailure(new ApiError(401, 'ended')).message).toBe('')
    expect(destructiveFailure(new Error('boom')).message).toBe('boom')
  })

  it('label destructive tasks', () => {
    expect(kindLabel('snapshot-delete')).toBe('刪除快照')
    expect(kindLabel('restore-apply')).toBe('套用還原')
    expect(kindLabel('backup')).toBe('立即備份')
  })
})

describe('restores and unit logs', () => {
  it('groups restores by service, newest first', () => {
    const groups = groupRestores([restore('web', 'A1'), restore('db', 'B1'), restore('web', 'A2')])
    expect(groups.map((g) => g.service)).toEqual(['db', 'web'])
    expect(groups[1].restores.map((r) => r.id)).toEqual(['A2', 'A1'])
  })

  it('reads a unit log on user request and explains failures', async () => {
    const { requests } = signedInApi({ 'GET /api/units/homelab-backup.timer/log': () => ({ status: 200, body: { unit: 'homelab-backup.service', log: 'x' } }) })
    expect((await loadUnitLog('homelab-backup.timer', 500)).log).toBe('x')
    expect(requests.at(-1)!.path).toBe('/api/units/homelab-backup.timer/log?lines=500')
    expect(requests.at(-1)!.headers['X-HB-Poll']).toBeUndefined()
    expect(unitLogError(new ApiError(503, 'journalctl failed'))).toContain('journalctl failed')
    expect(unitLogError(new ApiError(404, 'unknown unit'))).toBe('不是可查看紀錄的單元')
    expect(unitLogError(new ApiError(401, 'ended'))).toBe('')
  })

  it('routes #/restores', () => {
    expect(parseHash('#/restores').view).toBe('restores')
  })
})

describe('RestoresView', () => {
  const list = { restore_root: '/var/restore', restores: [restore('nextcloud', '20261203-100000-000000001')] }

  it('explains where restores come from when there are none', async () => {
    signedInApi({ 'GET /api/restores': () => ({ status: 200, body: { restore_root: '/var/restore', restores: [] } }) })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    expect(wrapper.text()).toContain('下載還原')
    expect(wrapper.text()).toContain('/var/restore')
  })

  it('applies a restore after the word and password; a wrong password keeps the dialog and does not sign out', async () => {
    const onUnauthorized = vi.fn()
    configureClient({ csrf: () => 'tok', onUnauthorized })
    let status = 403
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: list }),
      'POST /api/tasks': () => status === 201
        ? { status: 201, body: taskInfo({ kind: 'restore-apply' }) }
        : { status, body: { error: 'wrong password' } },
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('套用').click()
    await flushPromises()
    expect(document.body.textContent).toContain('取代 nextcloud 目前的服務資料')
    expect(document.body.querySelector('.confirm-destructive__word')?.textContent).toBe('nextcloud')
    expect(button('套用還原').disabled).toBe(true)
    await fill('確認字', 'nextcloud ')
    await fill('管理員密碼', 'bad')
    expect(button('套用還原').disabled).toBe(false)
    document.body.querySelector<HTMLInputElement>('.confirm-destructive input[type="checkbox"]')!.click()
    await flushPromises()
    button('套用還原').click()
    await flushPromises()
    expect(requests.at(-1)!.body).toEqual({
      kind: 'restore-apply', services: ['nextcloud'], restore_id: '20261203-100000-000000001', start: true,
      confirm: 'nextcloud', admin_password: 'bad',
    })
    expect(onUnauthorized).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('管理員密碼錯誤')
    expect(document.body.querySelector<HTMLInputElement>('input[aria-label="管理員密碼"]')!.value).toBe('')
    expect(button('套用還原').disabled).toBe(true)

    status = 201
    await fill('管理員密碼', 'good')
    button('套用還原').click()
    await flushPromises()
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('shows the throttle wait and deletes all restores with "delete"', async () => {
    let throttled = true
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: list }),
      'POST /api/tasks': () => throttled
        ? { status: 429, body: { error: 'too many wrong passwords' }, headers: { 'Retry-After': '42' } }
        : { status: 201, body: taskInfo({ kind: 'restore-clean' }) },
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('全部刪除').click()
    await flushPromises()
    await fill('確認字', 'delete')
    await fill('管理員密碼', 'pw')
    button('刪除').click()
    await flushPromises()
    expect(document.body.textContent).toContain('42 秒後再試')
    throttled = false
    await fill('管理員密碼', 'pw')
    button('刪除').click()
    await flushPromises()
    expect(requests.at(-1)!.body).toEqual({ kind: 'restore-clean', targets: ['all'], confirm: 'delete', admin_password: 'pw' })
  })
})

describe('snapshot delete', () => {
  const snaps: Snapshot[] = [
    { id: 'abcdef0123456789abcdef', short_id: 'abcdef01', time: '2026-12-03T03:00:00Z', hostname: 'h', paths: ['/x'], tags: ['service:nextcloud'], service: 'nextcloud' },
    { id: '99990000aaaabbbb', short_id: '99990000', time: '2026-12-02T03:00:00Z', hostname: 'h', paths: ['/y'], tags: [], service: null },
  ]

  it('is offered only for snapshots with a service and sends the full id', async () => {
    const { requests } = signedInApi({
      'GET /api/snapshots': () => ({ status: 200, body: { snapshots: snaps } }),
      'POST /api/tasks': () => ({ status: 201, body: taskInfo() }),
    })
    wrapper = mount(SnapshotsView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    expect([...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === '刪除')).toHaveLength(1)
    button('刪除').click()
    await flushPromises()
    expect(document.body.textContent).toContain('無法復原')
    document.body.querySelector<HTMLInputElement>('.confirm-destructive input[type="checkbox"]')!.click()
    await fill('確認字', 'nextcloud')
    await fill('管理員密碼', 'pw')
    expect(document.body.textContent).toContain('backupctl snapshots delete nextcloud abcdef0123456789abcdef --yes --prune')
    button('刪除快照').click()
    await flushPromises()
    expect(requests.at(-1)!.body).toEqual({
      kind: 'snapshot-delete', services: ['nextcloud'], snapshot: 'abcdef0123456789abcdef', prune: true,
      confirm: 'nextcloud', admin_password: 'pw',
    })
  })
})

describe('dashboard unit logs', () => {
  it('opens a unit log and reloads it with more lines', async () => {
    const { requests } = signedInApi({
      'GET /api/dashboard': () => ({ status: 200, body: dashboardFixture() }),
      'GET /api/units/homelab-backup-check.timer/log': () => ({ status: 200, body: { unit: 'homelab-backup-check.service', log: 'check ok\n' } }),
    })
    wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    const buttons = [...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === '紀錄')
    expect(buttons).toHaveLength(2)
    ;(buttons[1] as HTMLButtonElement).click()
    await flushPromises()
    expect(document.body.querySelector('pre.unit-log')?.textContent).toContain('check ok')
    expect(requests.at(-1)!.path).toBe('/api/units/homelab-backup-check.timer/log?lines=200')
    button('重新整理').click()
    await flushPromises()
    expect(requests.filter((r) => r.path.startsWith('/api/units/')).length).toBe(2)
  })
})
