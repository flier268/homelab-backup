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
  restoreInstallManifestRequest,
  snapshotDeleteRequest,
  startDestructiveTask,
} from '../src/domain/destructive'
import { forgetReauth, trackReauth } from '../src/domain/mfa'
import { groupRestores, loadUnitLog, restoreTarget, unitLogError } from '../src/domain/restores'
import { kindLabel } from '../src/domain/tasks'
import { dashboardFixture, signedInApi } from './helpers/fakeApi'

let wrapper: VueWrapper | undefined

afterEach(() => {
  forgetReauth()
  wrapper?.unmount()
  wrapper = undefined
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
  document.body.innerHTML = ''
  window.location.hash = ''
})

const ID = '20261203T120000-0123abcd'
const REAUTH = '確認身分的管理員密碼'
/** A confirmation window that lives (server and browser clocks agree here). */
const soon = () => new Date(Date.now() + 5 * 60_000).toISOString()
const c = { confirm: '  nextcloud ' }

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
      confirm: 'nextcloud', admin_password: '',
    })
    expect(destructiveArgv(apply, '/r/nextcloud/x').join(' ')).toBe('restore apply nextcloud /r/nextcloud/x --yes --start')

    const del = snapshotDeleteRequest('nextcloud', 'abcdef0123456789', false, c)
    expect(del).toEqual({
      kind: 'snapshot-delete', services: ['nextcloud'], snapshot: 'abcdef0123456789', prune: false,
      confirm: 'nextcloud', admin_password: '',
    })
    expect(destructiveArgv(snapshotDeleteRequest('nextcloud', 'abcdef0123456789', true, c)).join(' ')).toBe('snapshots delete nextcloud abcdef0123456789 --yes --prune')

    const one = restoreCleanRequest([restoreTarget(restore('gitea', 'R1'))], { confirm: 'delete' })
    expect(one).toEqual({ kind: 'restore-clean', targets: ['gitea/R1'], confirm: 'delete', admin_password: '' })
    expect(destructiveArgv(one).join(' ')).toBe('restore clean gitea/R1 --yes')
    const all = restoreCleanRequest(null, { confirm: 'delete' })
    expect(all.kind === 'restore-clean' && all.targets).toEqual(['all'])
    expect(destructiveArgv(all).join(' ')).toBe('restore clean --all --yes')

    const sha = 'ab'.repeat(32)
    const install = restoreInstallManifestRequest('nextcloud', '20261203-100000-000000001', sha, c)
    expect(install).toEqual({
      kind: 'restore-install-manifest', services: ['nextcloud'], restore_id: '20261203-100000-000000001', sha256: sha,
      confirm: 'nextcloud', admin_password: '',
    })
    expect(destructiveArgv(install, '/r/nextcloud/x').join(' ')).toBe(`restore install-manifest nextcloud /r/nextcloud/x --sha256 ${sha} --yes`)
  })

  it('post the body unchanged and open the task page', async () => {
    const { requests } = signedInApi({ 'POST /api/tasks': () => ({ status: 201, body: taskInfo() }) })
    const body = snapshotDeleteRequest('nextcloud', 'abcdef01', true, c)
    await startDestructiveTask(body)
    expect(requests.at(-1)!.body).toEqual(body)
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('map API errors to dialog messages', () => {
    expect(destructiveFailure(new ApiError(403, 'forbidden'))).toBe('已拒絕：forbidden')
    expect(destructiveFailure(new ApiError(429, 'too many', 37))).toContain('37 秒')
    expect(destructiveFailure(new ApiError(429, 'too many requests'))).toContain('too many requests')
    expect(destructiveFailure(new ApiError(422, 'type "x" to confirm'))).toContain('type "x" to confirm')
    expect(destructiveFailure(new ApiError(409, 'task T is still running'))).toBe('目前無法執行：task T is still running')
    expect(destructiveFailure(new ApiError(400, 'bad'))).toContain('bad')
    expect(destructiveFailure(new ApiError(401, 'ended'))).toBe('')
    expect(destructiveFailure(new Error('boom'))).toBe('boom')
  })

  it('label destructive tasks', () => {
    expect(kindLabel('snapshot-delete')).toBe('刪除快照')
    expect(kindLabel('restore-apply')).toBe('套用還原')
    expect(kindLabel('restore-install-manifest')).toBe('安裝 backup.yaml')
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

  const applyBody = {
    kind: 'restore-apply', services: ['nextcloud'], restore_id: '20261203-100000-000000001', start: true,
    confirm: 'nextcloud', admin_password: '',
  }

  async function submitIdentity(password: string): Promise<void> {
    await fill(REAUTH, password)
    document.body.querySelector(`input[aria-label="${REAUTH}"]`)!.closest('form')!.dispatchEvent(new Event('submit'))
    await flushPromises()
  }

  it('confirms the identity first, then the word; a wrong password does not sign out', async () => {
    const onUnauthorized = vi.fn()
    configureClient({ csrf: () => 'tok', onUnauthorized })
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: list }),
      'POST /api/reauth': (r) => (r.body as { password: string }).password === 'good'
        ? { status: 200, body: { reauth_expires_at: soon() } }
        : { status: 403, body: { error: 'wrong password' } },
      'POST /api/tasks': () => ({ status: 201, body: taskInfo({ kind: 'restore-apply' }) }),
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('套用').click()
    await flushPromises()
    // GET /api/mfa fails here: the password only
    expect(document.body.querySelector('input[aria-label="確認字"]')).toBeNull()
    await submitIdentity('bad')
    expect(onUnauthorized).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('管理員密碼錯誤')

    await submitIdentity('good')
    expect(document.body.textContent).toContain('取代 nextcloud 目前的服務資料')
    expect(document.body.querySelector('.confirm-destructive__word')?.textContent).toBe('nextcloud')
    expect(document.body.querySelector('input[aria-label="管理員密碼"]')).toBeNull()
    expect(button('套用還原').disabled).toBe(true)
    await fill('確認字', 'nextcloud ')
    expect(button('套用還原').disabled).toBe(false)
    document.body.querySelector<HTMLInputElement>('.confirm-destructive input[type="checkbox"]')!.click()
    await flushPromises()
    button('套用還原').click()
    await flushPromises()
    expect(requests.filter((r) => r.path === '/api/tasks').map((r) => r.body)).toEqual([applyBody])
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('skips the identity while the window lives, and asks and sends again when the server says it passed', async () => {
    trackReauth(soon())
    let live = false
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: list }),
      'POST /api/reauth': () => {
        live = true
        return { status: 200, body: { reauth_expires_at: soon() } }
      },
      'POST /api/tasks': () => live
        ? { status: 201, body: taskInfo({ kind: 'restore-apply' }) }
        : { status: 403, body: { error: 'confirm your password first', reauth_required: true } },
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('套用').click()
    await flushPromises()
    await fill('確認字', 'nextcloud')
    document.body.querySelector<HTMLInputElement>('.confirm-destructive input[type="checkbox"]')!.click()
    await flushPromises()
    button('套用還原').click()
    await flushPromises()
    expect(document.body.textContent).toContain('確認已逾時，請重新確認身分')
    await submitIdentity('good')
    expect(requests.filter((r) => r.path === '/api/tasks').map((r) => r.body)).toEqual([applyBody, applyBody])
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('shows a refusal and deletes all restores with "delete" while the confirmation window lives', async () => {
    trackReauth(soon())
    let busy = true
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: list }),
      'POST /api/tasks': () => busy
        ? { status: 409, body: { error: 'another task is running' } }
        : { status: 201, body: taskInfo({ kind: 'restore-clean' }) },
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('全部刪除').click()
    await flushPromises()
    await fill('確認字', 'delete')
    button('刪除').click()
    await flushPromises()
    expect(document.body.textContent).toContain('目前無法執行：another task is running')
    busy = false
    button('刪除').click()
    await flushPromises()
    expect(requests.at(-1)!.body).toEqual({ kind: 'restore-clean', targets: ['all'], confirm: 'delete', admin_password: '' })
    expect(requests.some((r) => r.path.startsWith('/api/reauth'))).toBe(false)
  })
})

describe('RestoresView backup.yaml review', () => {
  const sha = 'ab'.repeat(32)
  const fresh = restore('vaultwarden', '20261203-100000-000000002')
  const review = {
    service: 'vaultwarden', content: 'version: 1\nservice: vaultwarden\n', sha256: sha,
    target: '/srv/stacks/vaultwarden/backup.yaml', installed: false, target_exists: false, problem: '',
  }
  const manifestPath = 'GET /api/restores/vaultwarden/20261203-100000-000000002/manifest'

  it('shows the snapshot manifest and installs it only after review and confirmation', async () => {
    trackReauth(soon())
    const { requests } = signedInApi({
      'GET /api/restores': () => ({ status: 200, body: { restore_root: '/var/restore', restores: [restore('nextcloud', '20261203-100000-000000001'), fresh] } }),
      [manifestPath]: () => ({ status: 200, body: review }),
      'POST /api/tasks': () => ({ status: 201, body: taskInfo({ kind: 'restore-install-manifest' }) }),
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    // nextcloud has a local backup.yaml (dashboard): only vaultwarden is offered the review.
    expect(wrapper.text()).toContain('缺少 backup.yaml')
    expect([...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === '審核 backup.yaml')).toHaveLength(1)
    button('審核 backup.yaml').click()
    await flushPromises()
    expect(requests.some((r) => r.path === '/api/restores/vaultwarden/20261203-100000-000000002/manifest')).toBe(true)
    expect(document.body.querySelector('.manifest-review__content')?.textContent).toBe(review.content)
    expect(document.body.textContent).toContain('/srv/stacks/vaultwarden/backup.yaml')
    expect(document.body.textContent).toContain(sha)
    expect(button('安裝 backup.yaml').disabled).toBe(true)
    document.body.querySelector<HTMLInputElement>('.manifest-review input[type="checkbox"]')!.click()
    await flushPromises()
    button('安裝 backup.yaml').click()
    await flushPromises()
    expect(document.body.textContent).toContain(`backupctl restore install-manifest vaultwarden ${fresh.path} --sha256 ${sha} --yes`)
    expect(button('安裝 backup.yaml').disabled).toBe(true)
    await fill('確認字', 'vaultwarden')
    button('安裝 backup.yaml').click()
    await flushPromises()
    expect(requests.filter((r) => r.path === '/api/tasks').map((r) => r.body)).toEqual([{
      kind: 'restore-install-manifest', services: ['vaultwarden'], restore_id: '20261203-100000-000000002', sha256: sha,
      confirm: 'vaultwarden', admin_password: '',
    }])
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
  })

  it('offers no install when the service already has a backup.yaml or the target is taken', async () => {
    let body = { ...review, installed: true, problem: 'the service already has a local manifest' }
    signedInApi({
      'GET /api/restores': () => ({ status: 200, body: { restore_root: '/var/restore', restores: [fresh] } }),
      [manifestPath]: () => ({ status: 200, body }),
    })
    wrapper = mount(RestoresView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    button('審核 backup.yaml').click()
    await flushPromises()
    expect(document.body.textContent).toContain('不需要安裝，可以直接套用')
    expect([...document.body.querySelectorAll('button')].some((b) => b.textContent?.trim() === '安裝 backup.yaml')).toBe(false)

    body = { ...review, target_exists: true, problem: '/srv/stacks/vaultwarden/backup.yaml already exists' }
    button('審核 backup.yaml').click()
    await flushPromises()
    expect(document.body.textContent).toContain('無法安裝：/srv/stacks/vaultwarden/backup.yaml already exists')
    expect([...document.body.querySelectorAll('button')].some((b) => b.textContent?.trim() === '安裝 backup.yaml')).toBe(false)
  })
})

describe('snapshot delete', () => {
  const snaps: Snapshot[] = [
    { id: 'abcdef0123456789abcdef', short_id: 'abcdef01', time: '2026-12-03T03:00:00Z', hostname: 'h', paths: ['/x'], tags: ['service:nextcloud'], service: 'nextcloud' },
    { id: '99990000aaaabbbb', short_id: '99990000', time: '2026-12-02T03:00:00Z', hostname: 'h', paths: ['/y'], tags: [], service: null },
  ]

  it('is offered only for snapshots with a service and sends the full id', async () => {
    trackReauth(soon())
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
    expect(document.body.textContent).toContain('backupctl snapshots delete nextcloud abcdef0123456789abcdef --yes --prune')
    button('刪除快照').click()
    await flushPromises()
    expect(requests.at(-1)!.body).toEqual({
      kind: 'snapshot-delete', services: ['nextcloud'], snapshot: 'abcdef0123456789abcdef', prune: true,
      confirm: 'nextcloud', admin_password: '',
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
