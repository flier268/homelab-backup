// @vitest-environment happy-dom

import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import type { TaskInfo, TaskRequest } from '../src/api/types'
import AuditView from '../src/components/audit/AuditView.vue'
import DashboardView from '../src/components/dashboard/DashboardView.vue'
import FinishSteps from '../src/components/setup/FinishSteps.vue'
import TaskDetailView from '../src/components/tasks/TaskDetailView.vue'
import TaskDialog from '../src/components/tasks/TaskDialog.vue'
import TasksView from '../src/components/tasks/TasksView.vue'
import { normalizeRequest, taskArgv } from '../src/domain/tasks'
import { dashboardFixture, signedInApi } from './helpers/fakeApi'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  document.body.innerHTML = ''
  window.location.hash = ''
})

const ID = '20261203T120000-0123abcd'

function taskInfo(overrides: Partial<TaskInfo> = {}): TaskInfo {
  return {
    id: ID, kind: 'backup', services: ['nextcloud'], created_at: '2026-12-03T12:00:00Z', argv: ['backup', 'nextcloud'],
    status: 'running', started_at: '2026-12-03T12:00:01Z', finished_at: null, exit_code: null, cancel_requested: false,
    ...overrides,
  }
}

describe('task requests', () => {
  it('mirror the server argv and drop fields a kind does not take', () => {
    const cases: [TaskRequest, string, TaskRequest][] = [
      [{ kind: 'backup', services: [] }, 'backup', { kind: 'backup' }],
      [{ kind: 'backup', services: ['a', 'b'] }, 'backup a b', { kind: 'backup', services: ['a', 'b'] }],
      [{ kind: 'validate', services: ['x'] }, 'validate', { kind: 'validate' }],
      [{ kind: 'repo-test' }, 'repo test', { kind: 'repo-test' }],
      [{ kind: 'repo-check' }, 'repo check --no-wait', { kind: 'repo-check' }],
      [{ kind: 'repo-maintain', dry_run: true }, 'repo maintain --no-wait --dry-run', { kind: 'repo-maintain', dry_run: true }],
      [{ kind: 'repo-maintain', dry_run: false }, 'repo maintain --no-wait', { kind: 'repo-maintain' }],
      [{ kind: 'repo-unlock' }, 'repo unlock', { kind: 'repo-unlock' }],
      [{ kind: 'repo-init' }, 'repo init', { kind: 'repo-init' }],
      [{ kind: 'restore', services: ['web'], snapshot: 'latest' }, 'restore web --snapshot latest --yes', { kind: 'restore', services: ['web'] }],
      [{ kind: 'restore', services: ['web'], snapshot: '0123abcd' }, 'restore web --snapshot 0123abcd --yes', { kind: 'restore', services: ['web'], snapshot: '0123abcd' }],
    ]
    for (const [request, argv, normalized] of cases) {
      expect(taskArgv(request).join(' ')).toBe(argv)
      expect(normalizeRequest(request)).toEqual(normalized)
    }
  })
})

describe('TaskDialog', () => {
  it('previews the command, requires a service for restore and posts the request', async () => {
    const { requests } = signedInApi({
      'POST /api/tasks': () => ({ status: 201, body: taskInfo({ kind: 'repo-maintain', argv: ['repo', 'maintain', '--no-wait', '--dry-run'] }) }),
    })
    const wrapper = mount(TaskDialog, { props: { modelValue: true }, global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    const vm = wrapper.vm as unknown as { form: { kind: string; service: string; dryRun: boolean } }
    expect(document.body.textContent).toContain('backupctl backup')

    vm.form.kind = 'restore'
    await nextTick()
    expect(document.body.textContent).toContain('只下載到 restore_root，不會覆寫服務資料')
    const start = () => [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('開始'))!
    expect(start().disabled).toBe(true)

    vm.form.kind = 'repo-maintain'
    vm.form.dryRun = true
    await nextTick()
    expect(document.body.textContent).toContain('backupctl repo maintain --no-wait --dry-run')
    start().click()
    await flushPromises()
    const post = requests.find((r) => r.method === 'POST' && r.path === '/api/tasks')!
    expect(post.body).toEqual({ kind: 'repo-maintain', dry_run: true })
    expect(post.headers['X-CSRF-Token']).toBeUndefined() // no session store in this unit test
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
    wrapper.unmount()
  })
})

describe('TasksView', () => {
  it('disables starting when tasks are unavailable', async () => {
    signedInApi({
      'GET /api/tasks': () => ({ status: 200, body: { backend: '', survives_restart: false, unavailable: 'tasks need systemd', kinds: [], tasks: [] } }),
    })
    const wrapper = mount(TasksView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('tasks need systemd')
    const button = wrapper.findAll('button').find((b) => b.text().includes('新增任務'))!
    expect(button.attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('lists tasks and warns about the child backend', async () => {
    signedInApi({
      'GET /api/tasks': () => ({
        status: 200,
        body: { backend: 'child', survives_restart: false, unavailable: null, kinds: [], tasks: [taskInfo(), taskInfo({ id: '20261203T110000-00000000', status: 'lost', argv: ['validate'] })] },
      }),
    })
    const wrapper = mount(TasksView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    const text = wrapper.text()
    expect(text).toContain('重新啟動網頁服務會中斷執行中的任務')
    expect(text).toContain('backupctl backup nextcloud')
    expect(text).toContain('執行中')
    expect(text).toContain('已中斷')
    wrapper.unmount()
  })
})

describe('TaskDetailView', () => {
  it('appends log chunks across polls, stops when done, and cancels', async () => {
    const chunks = [
      { data: '$ backupctl backup nextcloud\n', offset: 29, size: 29, status: 'running', done: false },
      { data: 'snapshot saved\n', offset: 44, size: 44, status: 'running', done: false },
      { data: '[exit status 0]\n', offset: 60, size: 60, status: 'succeeded', done: true },
    ]
    let status = 'running'
    const { requests } = signedInApi({
      ['GET /api/tasks/' + ID]: () => ({ status: 200, body: taskInfo({ status: status as TaskInfo['status'], exit_code: status === 'running' ? null : 0 }) }),
      ['GET /api/tasks/' + ID + '/log']: () => {
        const c = chunks.shift()!
        status = c.status
        return { status: 200, body: c }
      },
      ['POST /api/tasks/' + ID + '/cancel']: () => ({ status: 202 }),
    })
    vi.useFakeTimers()
    const wrapper = mount(TaskDetailView, { props: { id: ID, pollMs: 1000 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.find('pre').text()).toContain('$ backupctl backup nextcloud')
    const offsets = () => requests.filter((r) => r.path.includes('/log')).map((r) => r.path.split('offset=')[1])
    expect(offsets()).toEqual(['0'])
    expect(requests.find((r) => r.path.includes('/log'))!.headers['X-HB-Poll']).toBe('1')

    await vi.advanceTimersByTimeAsync(1000)
    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(offsets()).toEqual(['0', '29', '44'])
    expect(wrapper.find('pre').text()).toContain('snapshot saved\n[exit status 0]')
    expect(wrapper.text()).toContain('成功')
    await vi.advanceTimersByTimeAsync(5000)
    expect(offsets()).toHaveLength(3) // stopped after done
    wrapper.unmount()
  })

  it('sends the cancel request after confirmation', async () => {
    const { requests } = signedInApi({
      ['GET /api/tasks/' + ID]: () => ({ status: 200, body: taskInfo() }),
      ['GET /api/tasks/' + ID + '/log']: () => ({ status: 200, body: { data: '', offset: 0, size: 0, status: 'running', done: false } }),
      ['POST /api/tasks/' + ID + '/cancel']: () => ({ status: 202 }),
    })
    const wrapper = mount(TaskDetailView, { props: { id: ID, pollMs: 0 }, global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    await wrapper.findAll('button').find((b) => b.text() === '取消')!.trigger('click')
    await flushPromises()
    const confirm = [...document.querySelectorAll('.el-message-box button')].find((b) => b.textContent?.includes('取消任務')) as HTMLButtonElement
    confirm.click()
    await flushPromises()
    expect(requests.some((r) => r.method === 'POST' && r.path === `/api/tasks/${ID}/cancel`)).toBe(true)
    wrapper.unmount()
  })
})

describe('Dashboard actions', () => {
  it('toggles a timer and keeps the switch when the server refuses', async () => {
    let enabled = false
    const { requests } = signedInApi({
      'GET /api/dashboard': () => ({
        status: 200,
        body: dashboardFixture({
          units: [{ unit: 'homelab-backup.timer', active_state: 'inactive', sub_state: 'dead', unit_file_state: enabled ? 'enabled' : 'disabled', result: '', next_run: '', last_run: '' }],
        }),
      }),
      'POST /api/timers/homelab-backup.timer': () => ({ status: 409, body: { error: 'run a backup successfully first' } }),
    })
    const wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    const sw = wrapper.find('.el-switch')
    expect(sw.classes()).not.toContain('is-checked')
    await sw.trigger('click')
    await flushPromises()
    const post = requests.find((r) => r.method === 'POST')!
    expect(post.path).toBe('/api/timers/homelab-backup.timer')
    expect(post.body).toEqual({ enabled: true })
    expect(document.body.textContent).toContain('run a backup successfully first')
    expect(wrapper.find('.el-switch').classes()).not.toContain('is-checked')
    enabled = true
    wrapper.unmount()
  })

  it('starts a backup of one service', async () => {
    const { requests } = signedInApi({
      'POST /api/tasks': () => ({ status: 201, body: taskInfo() }),
    })
    const wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    await wrapper.findAll('button').find((b) => b.text() === '立即備份')!.trigger('click')
    await flushPromises()
    expect(requests.some((r) => r.method === 'POST')).toBe(false) // asks first
    const start = [...document.querySelectorAll('.el-message-box button')].find((b) => b.textContent?.includes('開始備份')) as HTMLButtonElement
    start.click()
    await flushPromises()
    expect(requests.find((r) => r.method === 'POST')!.body).toEqual({ kind: 'backup', services: ['nextcloud'] })
    expect(window.location.hash).toBe(`#/tasks/${ID}`)
    wrapper.unmount()
  })
})

describe('AuditView', () => {
  it('renders entries with labels', async () => {
    signedInApi({
      'GET /api/audit': () => ({
        status: 200,
        body: { entries: [
          { time: '2026-12-03T12:00:00Z', client: '127.0.0.1', action: 'task.start', detail: `${ID} backupctl validate` },
          { time: '2026-12-03T11:59:00Z', client: '127.0.0.1', action: 'login.failed' },
        ] },
      }),
    })
    const wrapper = mount(AuditView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const text = wrapper.text()
    expect(text).toContain('啟動任務')
    expect(text).toContain('登入失敗')
    expect(text).toContain('backupctl validate')
    wrapper.unmount()
  })
})

describe('FinishSteps errors', () => {
  it('shows accurate 409 messages for timer enable and manual backup', async () => {
    signedInApi({
      'POST /api/timers/homelab-backup.timer': () => ({
        status: 409,
        body: { error: 'run a backup successfully first (a manual backup task), then enable the schedule' },
      }),
      'POST /api/tasks': () => ({
        status: 409,
        body: { error: 'another task is running' },
      }),
    })
    const timerWrapper = mount(FinishSteps, {
      props: { step: 'timer', services: ['demo'] },
      global: { plugins: [ElementPlus] },
    })
    await timerWrapper.find('button').trigger('click')
    await flushPromises()
    expect(timerWrapper.text()).toContain('請先手動成功執行一次備份，再啟用備份排程。')
    expect(timerWrapper.text()).not.toContain('備份、檢查或維護正在執行')
    timerWrapper.unmount()

    const backupWrapper = mount(FinishSteps, {
      props: { step: 'backup', services: ['demo'] },
      global: { plugins: [ElementPlus] },
    })
    await backupWrapper.find('button').trigger('click')
    await flushPromises()
    expect(backupWrapper.text()).toContain('目前無法啟動任務：another task is running')
    expect(backupWrapper.text()).not.toContain('備份、檢查或維護正在執行')
    backupWrapper.unmount()
  })
})
