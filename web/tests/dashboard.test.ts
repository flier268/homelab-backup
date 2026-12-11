// @vitest-environment happy-dom

import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import DashboardView from '../src/components/dashboard/DashboardView.vue'
import SnapshotsView from '../src/components/snapshots/SnapshotsView.vue'
import { dashboardFixture, installFakeApi, signedInApi } from './helpers/fakeApi'

afterEach(() => {
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
})

describe('DashboardView', () => {
  it('shows host, services, units and problems', async () => {
    const { requests } = signedInApi()
    const wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    const text = wrapper.text()
    expect(requests[0].headers['X-HB-Poll']).toBe('1')
    expect(text).toContain('server-a')
    expect(text).toContain('rest:https://backup:***@nas.lan:8000/server-a')
    expect(text).toContain('閒置')
    expect(text).toContain('Nextcloud')
    expect(text).toContain('逾期未成功')
    expect(text).toContain('restic backup failed')
    expect(text).toContain('備份排程未啟用')
    expect(text).toContain('Repository 檢查')
    expect(text).toContain('/srv/stacks/broken/backup.yaml')
    wrapper.unmount()
  })

  it('shows the lock holder and a config error', async () => {
    installFakeApi({
      'GET /api/dashboard': () => ({
        status: 200,
        body: dashboardFixture({
          config_error: 'missing /etc/homelab-backup/config.yaml',
          lock: { pid: 4242, started: '2026-12-03T11:00:00Z' },
          services: [],
          units: [],
          manifest_errors: [],
        }),
      }),
    })
    const wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('無法讀取全域設定')
    expect(wrapper.text()).toContain('missing /etc/homelab-backup/config.yaml')
    expect(wrapper.text()).toContain('PID 4242')
    expect(wrapper.text()).not.toContain('備份排程未啟用')
    wrapper.unmount()
  })

  it('shows lslocks hint when the lock file has no holder metadata', async () => {
    installFakeApi({
      'GET /api/dashboard': () => ({
        status: 200,
        body: dashboardFixture({
          lock: { pid: 0, started: '' },
        }),
      }),
    })
    const wrapper = mount(DashboardView, { props: { pollMs: 0 }, global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('PID —，開始於 —')
    expect(wrapper.text()).toContain('sudo lslocks | grep backupctl.lock')
    wrapper.unmount()
  })
})

describe('SnapshotsView', () => {
  it('lists snapshots newest first and filters by service', async () => {
    const { requests } = signedInApi({
      'GET /api/snapshots': () => ({
        status: 200,
        body: {
          snapshots: [
            { id: 'b'.repeat(64), short_id: 'bbbbbbbb', time: '2026-12-02T03:00:00Z', hostname: 'server-a', paths: ['/x'], tags: ['service:gitea'], service: 'gitea' },
            { id: 'a'.repeat(64), short_id: 'aaaaaaaa', time: '2026-12-01T03:00:00Z', hostname: 'server-a', paths: ['/var/lib/homelab-backup/staging/nextcloud'], tags: ['service:nextcloud'], service: 'nextcloud' },
          ],
        },
      }),
    })
    const wrapper = mount(SnapshotsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const text = wrapper.text()
    // Shown in the server's order (newest first).
    expect(text.indexOf('bbbbbbbb')).toBeLessThan(text.indexOf('aaaaaaaa'))
    expect(requests.some((r) => r.path === '/api/snapshots')).toBe(true)
    wrapper.unmount()
  })

  it('lists snapshots of services without a backup.yaml and filters them', async () => {
    signedInApi({
      'GET /api/snapshots': () => ({
        status: 200,
        body: {
          manifest_error: null,
          snapshots: [
            { id: 'c'.repeat(64), short_id: 'cccccccc', time: '2026-12-03T03:00:00Z', hostname: 'server-a', paths: ['/x'], tags: ['service:minecraft'], service: 'minecraft', manifest_missing: true },
            { id: 'b'.repeat(64), short_id: 'bbbbbbbb', time: '2026-12-02T03:00:00Z', hostname: 'server-a', paths: ['/x'], tags: ['service:gitea'], service: 'gitea', manifest_missing: false },
            { id: 'a'.repeat(64), short_id: 'aaaaaaaa', time: '2026-12-01T03:00:00Z', hostname: 'server-a', paths: ['/x'], tags: [], service: null, manifest_missing: null },
          ],
        },
      }),
    })
    const wrapper = mount(SnapshotsView, { global: { plugins: [ElementPlus] }, attachTo: document.body })
    await flushPromises()
    let text = wrapper.text()
    // Every snapshot is listed; the one without a backup.yaml is marked.
    expect(text).toContain('cccccccc')
    expect(text).toContain('bbbbbbbb')
    expect(text).toContain('aaaaaaaa')
    expect(text).toContain('缺少 backup.yaml')
    expect(text).toContain('minecraft 在 services_root 下沒有 backup.yaml')
    expect(text).toContain('只顯示缺少 backup.yaml（1）')
    // It can still be downloaded.
    expect(wrapper.findAll('button').filter((b) => b.text() === '下載還原')).toHaveLength(2)
    // The repository's services join the service filter.
    await wrapper.find('.el-select').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('minecraft')

    await wrapper.find('input[type="checkbox"]').setValue(true)
    await flushPromises()
    text = wrapper.text()
    expect(text).toContain('cccccccc')
    expect(text).not.toContain('bbbbbbbb')
    expect(text).not.toContain('aaaaaaaa')
    wrapper.unmount()
  })

  it('says when services_root cannot be read', async () => {
    signedInApi({
      'GET /api/snapshots': () => ({
        status: 200,
        body: { manifest_error: 'control directory is group/world writable: /srv/stacks', snapshots: [] },
      }),
    })
    const wrapper = mount(SnapshotsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('無法判斷哪些快照缺少 backup.yaml')
    expect(wrapper.text()).toContain('group/world writable')
    await wrapper.find('input[type="checkbox"]').setValue(true)
    await flushPromises()
    expect(wrapper.text()).toContain('沒有缺少 backup.yaml 的快照')
    wrapper.unmount()
  })

  it('explains a busy listing', async () => {
    signedInApi({ 'GET /api/snapshots': () => ({ status: 409, body: { error: 'busy' } }) })
    const wrapper = mount(SnapshotsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('已有快照查詢在執行，請稍候')
    wrapper.unmount()
  })
})
