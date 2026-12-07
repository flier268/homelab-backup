// @vitest-environment happy-dom

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { parse } from 'yaml'
import App from '../src/App.vue'
import type { FileDoc, Storage } from '../src/api/types'
import { resetSessionForTests } from '../src/composables/useSession'
import { sessionInfo, signedInApi } from './helpers/fakeApi'


/** A confirmation window that has already passed: every dialog asks again. */
const PASSED = '2000-01-01T00:05:00Z'

let wrapper: VueWrapper | undefined

async function mountApp(hash: string): Promise<VueWrapper> {
  window.location.hash = hash
  wrapper = mount(App, { attachTo: document.body, global: { plugins: [ElementPlus] } })
  await flushPromises()
  return wrapper
}

function button(text: string) {
  const found = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.trim() === text)
  if (!found) throw new Error(`no button ${text}`)
  return found
}

function setInput(label: string, value: string): void {
  const input = document.body.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!
  input.value = value
  input.dispatchEvent(new Event('input'))
}

async function submitAround(label: string): Promise<void> {
  document.body.querySelector(`input[aria-label="${label}"]`)!.closest('form')!.dispatchEvent(new Event('submit'))
  await flushPromises()
}

/** Opens 變更密碼 and confirms the current password (step 1). */
async function confirmCurrent(current: string): Promise<void> {
  button('變更密碼').click()
  await flushPromises()
  setInput('確認身分的管理員密碼', current)
  await flushPromises()
  await submitAround('確認身分的管理員密碼')
}

/** Step 2: the new password twice. */
async function submitNew(next = 'a brand new password'): Promise<void> {
  setInput('新密碼', next)
  setInput('再輸入一次新密碼', next)
  await flushPromises()
  await submitAround('新密碼')
}

const reauthOK = { 'POST /api/reauth': () => ({ status: 200, body: { reauth_expires_at: PASSED } }) }

beforeEach(() => resetSessionForTests())
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  document.body.innerHTML = ''
  resetSessionForTests()
  vi.unstubAllGlobals()
})

const config = 'version: 1\n# where backups go\nhost_id: server-a\nrepository: /mnt/backup/restic\n'

describe('M6 views', () => {
  it('opens config.yaml from the server, shows the diff and saves with If-Match', async () => {
    let saved: FileDoc = { path: '/etc/homelab-backup/config.yaml', exists: true, content: config, etag: 'e1' }
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [] } }),
      'GET /api/config': () => ({ status: 200, body: saved }),
      'PUT /api/config': (r) => {
        saved = { ...saved, content: (r.body as { content: string }).content, etag: 'e2' }
        return { status: 200, body: saved }
      },
    })
    await mountApp('#/editor/overview')
    button('從伺服器開啟').click()
    await flushPromises()
    expect(wrapper!.text()).toContain('正在編輯伺服器上的 config.yaml')
    expect(wrapper!.text()).toContain('主機與服務位置')

    const hostInput = wrapper!.find('input[placeholder="server-a"]')
    await hostInput.setValue('server-b')
    expect(wrapper!.text()).toContain('未儲存')
    button('儲存到伺服器').click()
    await flushPromises()
    expect(document.body.textContent).toContain('註解會消失')
    expect(document.body.querySelector('.diff-add')?.textContent).toContain('server-b')
    button('寫入伺服器').click()
    await flushPromises()
    const put = requests.find((r) => r.method === 'PUT')!
    expect(put.headers['If-Match']).toBe('"e1"')
    expect((put.body as { content: string }).content).toContain('host_id: server-b')
    expect(wrapper!.text()).not.toContain('未儲存')
  })

  it('keeps the draft and offers waiting when a backup holds the lock', async () => {
    signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [] } }),
      'GET /api/config': () => ({ status: 200, body: { path: 'c', exists: true, content: config, etag: 'e1' } }),
      'PUT /api/config': () => ({ status: 409, body: { error: 'a backup is running', lock_busy: true } }),
    })
    await mountApp('#/editor/overview')
    button('從伺服器開啟').click()
    await flushPromises()
    await wrapper!.find('input[placeholder="server-a"]').setValue('server-c')
    button('儲存到伺服器').click()
    await flushPromises()
    button('寫入伺服器').click()
    await flushPromises()
    expect(wrapper!.text()).toContain('草稿仍保留著')
    expect(wrapper!.text()).toContain('儲存於鎖釋放後')
    expect((wrapper!.find('input[placeholder="server-a"]').element as HTMLInputElement).value).toBe('server-c')
  })

  it('shows env keys and remotes but never values', async () => {
    const file = { field: 'x', path: '/etc/homelab-backup/repository.env', exists: true, version: 'v1', modified_at: null, error: null }
    const storage: Storage = {
      repository: 's3:https://s3.example.com/b', config_error: null,
      password_file: { ...file, path: '/etc/homelab-backup/restic-password' },
      repository_env_file: file, env_keys: ['AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY'],
      rclone_config: { ...file, path: null, exists: false, version: 'absent' }, rclone_remotes: [],
      rclone_version: null, rclone_required: false,
    }
    const { requests } = signedInApi({
      'GET /api/storage': () => ({ status: 200, body: storage }),
      'PUT /api/storage/env': () => ({ status: 200, body: { path: file.path, version: 'v2', modified_at: null } }),
    })
    await mountApp('#/storage')
    expect(wrapper!.text()).toContain('AWS_SECRET_ACCESS_KEY')
    expect(wrapper!.text()).toContain('沒有設定 rclone_config')
    await wrapper!.find('input[placeholder="AWS_ACCESS_KEY_ID"]').setValue('AWS_DEFAULT_REGION')
    const inputs = wrapper!.findAll('input[type="password"]')
    await inputs[inputs.length - 1].setValue('eu-west-1')
    button('寫入').click()
    await flushPromises()
    const put = requests.find((r) => r.path === '/api/storage/env')!
    expect(put.headers['If-Match']).toBe('"v1"')
    expect(put.body).toEqual({ set: { AWS_DEFAULT_REGION: 'eu-west-1' }, remove: [] })
  })

  it('a wrong current password does not sign the user out and shows no other field', async () => {
    signedInApi({ 'POST /api/reauth': () => ({ status: 403, body: { error: 'wrong password' } }) })
    await mountApp('#/settings')
    expect(document.body.querySelector('.settings-view form')).toBeNull()
    await confirmCurrent('not my password')
    expect(document.body.textContent).toContain('管理員密碼錯誤')
    expect(document.body.querySelector('input[aria-label="新密碼"]')).toBeNull()
    expect(window.location.hash).toBe('#/settings')
  })

  it('adopts the new session after a password change', async () => {
    const { requests } = signedInApi({
      ...reauthOK,
      'POST /api/password': () => ({ status: 200, body: sessionInfo({ csrf: 'after-change' }) }),
      'POST /api/session/refresh': () => ({ status: 200, body: sessionInfo({ csrf: 'after-change' }) }),
    })
    await mountApp('#/settings')
    await confirmCurrent('correct horse battery')
    expect(requests.find((r) => r.path === '/api/reauth')!.body).toEqual({ password: 'correct horse battery' })
    await submitNew()
    expect(requests.find((r) => r.path === '/api/password')!.body).toEqual({ new: 'a brand new password' })
    button('登出').click()
    await flushPromises()
    expect(requests.find((r) => r.path === '/api/logout')!.headers['X-CSRF-Token']).toBe('after-change')
  })

  it('asks the current password again when the confirmation has expired', async () => {
    signedInApi({
      ...reauthOK,
      'POST /api/password': () => ({ status: 403, body: { error: 'confirm your password first', reauth_required: true } }),
    })
    await mountApp('#/settings')
    await confirmCurrent('correct horse battery')
    await submitNew()
    expect(document.body.textContent).toContain('確認已逾時，請重新確認身分')
    expect(document.body.querySelector('input[aria-label="確認身分的管理員密碼"]')).not.toBeNull()
    expect(window.location.hash).toBe('#/settings')
  })

  it('opens the first-run wizard on a host without config.yaml', async () => {
    const absent = { field: '', path: null, exists: false, version: 'absent', modified_at: null, error: null }
    signedInApi({
      'GET /api/config': () => ({ status: 200, body: { path: '/etc/homelab-backup/config.yaml', exists: false, content: '', etag: 'absent' } }),
      'GET /api/storage': () => ({ status: 200, body: {
        repository: null, config_error: 'no such file', password_file: absent, repository_env_file: absent,
        env_keys: [], rclone_config: absent, rclone_remotes: [], rclone_version: null, rclone_required: false,
      } }),
    })
    await mountApp('#/dashboard')
    await flushPromises()
    expect(window.location.hash).toBe('#/setup')
    expect(wrapper!.text()).toContain('首次設定')
    expect(wrapper!.text()).toContain('寫入 config.yaml')
  })

  it('shows a shell command for manifest permission errors in schedules', async () => {
    const path = '/srv/stacks/Caddy/backup.yaml'
    const command = `sudo chown root -- ${path}`
    signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'Caddy', path, exists: true, service: null, error: 'control file is not owned by root', suggested_command: command },
      ] } }),
    })
    await mountApp('#/schedules')
    expect(wrapper!.text()).toContain(command)
    expect(wrapper!.text()).not.toContain('用設定編輯器修正')
    expect(wrapper!.text()).not.toContain('建立第一個服務')
  })

  it('runs a service immediately with its schedule and the backup timer disabled', async () => {
    const path = '/srv/stacks/nextcloud/backup.yaml'
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'nextcloud', path, exists: true, service: 'nextcloud', error: null },
      ] } }),
      'GET /api/manifest': () => ({ status: 200, body: {
        path, exists: true, content: 'service: nextcloud\nschedule:\n  enabled: false\n', etag: 'm1',
      } }),
      'POST /api/tasks': () => ({ status: 201, body: { id: 'manual-backup' } }),
    })
    await mountApp('#/schedules')
    expect(wrapper!.text()).toContain('目前停用')
    expect(wrapper!.find('[role="switch"]').attributes('aria-checked')).toBe('false')
    button('立即執行').click()
    await flushPromises()
    expect(requests.some((r) => r.method === 'POST')).toBe(false)
    button('開始備份').click()
    await flushPromises()
    expect(requests.filter((r) => r.method !== 'GET')).toMatchObject([
      { method: 'POST', path: '/api/tasks', body: { kind: 'backup', services: ['nextcloud'] } },
    ])
    expect(window.location.hash).toBe('#/tasks/manual-backup')
  })

  it('edits a schedule and previews the next runs', async () => {
    const manifest = 'version: 1\nservice: web\nschedule:\n  cron: "0 3 * * *"\n'
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'web', path: '/srv/stacks/web/backup.yaml', exists: true, service: 'web', error: null },
      ] } }),
      'GET /api/manifest': () => ({ status: 200, body: { path: 'p', exists: true, content: manifest, etag: 'm1' } }),
      'POST /api/schedule/preview': () => ({ status: 200, body: { cron: '15 4 * * *', timezone: 'Asia/Taipei', next: ['2026-12-04T04:15:00+08:00'] } }),
      'PUT /api/manifest/schedule': () => ({ status: 200, body: { path: 'p', exists: true, content: manifest, etag: 'm2' } }),
    })
    vi.useFakeTimers({ shouldAdvanceTime: true })
    await mountApp('#/schedules')
    await wrapper!.find('input[placeholder="30 3 * * *"]').setValue('15 4 * * *')
    vi.advanceTimersByTime(500)
    await flushPromises()
    vi.useRealTimers()
    expect(wrapper!.text()).toContain('Asia/Taipei')
    button('儲存排程').click()
    await flushPromises()
    const put = requests.find((r) => r.method === 'PUT')!
    expect(put.path).toBe('/api/manifest/schedule?dir=web')
    expect(put.headers['If-Match']).toBe('"m1"')
    expect(put.body).toEqual({ cron: '15 4 * * *', enabled: true, retry_after: '', max_lateness: '' })
  })

  it('lists server files on entry and blocks a missing Compose file before saving', async () => {
    const path = '/srv/stacks/web/backup.yaml'
    const manifest = 'version: 1\nservice: web\nschedule:\n  enabled: false\nretention:\n  keep_last: 3\n'
      + 'compose:\n  files: [missing.yaml]\n'
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'web', path, exists: true, service: 'web', error: null },
      ] } }),
      'GET /api/manifest': () => ({ status: 200, body: { path, exists: true, content: manifest, etag: 'm1' } }),
      'GET /api/inventory': () => ({ status: 200, text: '{"format":"homelab-backup-inventory","version":1,"root":"."}\n{"path":"compose.yaml","type":"file"}\n' }),
    })
    await mountApp('#/schedules')
    const prior = requests.filter((r) => r.path === '/api/manifests').length
    button('設定編輯器').click()
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await flushPromises()
    expect(requests.filter((r) => r.path === '/api/manifests')).toHaveLength(prior + 1)
    const selects = wrapper!.findAllComponents({ name: 'ElSelect' })
    selects[0].vm.$emit('update:modelValue', 'service:web')
    await flushPromises()
    button('從伺服器開啟').click()
    await flushPromises()
    expect(wrapper!.text()).toContain('找不到一般檔案：missing.yaml')
    expect(button('儲存到伺服器')).toHaveProperty('disabled', true)
    const composeFiles = wrapper!.findAllComponents({ name: 'ElSelect' })
      .find((select) => select.props('ariaLabel') === 'Compose files')!
    expect(composeFiles.findAllComponents({ name: 'ElOption' }).map((option) => option.props('value')))
      .toContain('compose.yaml')
    composeFiles.vm.$emit('update:modelValue', ['compose.yaml'])
    await flushPromises()
    expect(button('儲存到伺服器')).toHaveProperty('disabled', false)

    await wrapper!.find('input[type="radio"][value="local"]').setValue(true)
    expect(wrapper!.findAll('button').map((b) => b.text())).not.toContain('儲存到伺服器')
    await wrapper!.find('input[type="radio"][value="server"]').setValue(true)
    expect(wrapper!.text()).toContain('未儲存')
    expect(wrapper!.find('input[placeholder="minecraft"]').element).toHaveProperty('value', 'web')
  })

  it('prefills a new backup.yaml from Compose and adds missing sources', async () => {
    const path = '/srv/stacks/apps/shop/backup.yaml'
    const compose = {
      files: ['docker-compose.yml', 'compose.override.yml'], env_file: '.env', services: ['web', 'db'],
      volumes: [{ key: 'db-data' }, { key: 'shared', name: 'company_shared' }], paths: [
        { path: 'app.env', file: true, services: ['web'] }, { path: 'conf/site', file: false, services: ['web'] },
        { path: 'data', file: false, services: ['db'] }, { path: 'db-config', file: false, services: ['db'] },
        { path: 'settings.json', file: true, services: ['web'] }, { path: 'shared.json', file: true, services: ['db', 'web'] },
      ],
      skipped: [{ value: '/mnt/nas', reason: 'outside' }, { value: '/mnt/pg', reason: 'outside', database: 'pg' }], error: '',
      databases: [{ service: 'pg', kind: 'postgres', volumes: [{ key: 'pg-data' }], paths: [] }],
    }
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'apps/shop', path, exists: false, service: null, error: null },
      ] } }),
      'GET /api/manifest': () => ({ status: 200, body: { path, exists: false, content: '', etag: 'absent', compose } }),
      'GET /api/compose': () => ({ status: 200, body: { ...compose, volumes: [...compose.volumes, { key: 'data' }] } }),
      'GET /api/inventory': () => ({ status: 200, text: '{"format":"homelab-backup-inventory","version":1,"root":"."}\n'
        + ['docker-compose.yml', 'compose.override.yml', '.env'].map((file) => `{"path":"${file}","type":"file"}\n`).join('') }),
      'PUT /api/manifest': () => ({ status: 200, body: { path, exists: true, content: '', etag: 'm1' } }),
    })
    vi.useFakeTimers({ shouldAdvanceTime: true })
    await mountApp('#/editor/sources')
    wrapper!.findComponent({ name: 'ElSelect' }).vm.$emit('update:modelValue', 'service:apps/shop')
    await flushPromises()
    button('從伺服器開啟').click()
    await flushPromises()
    vi.advanceTimersByTime(400)
    await flushPromises()
    vi.useRealTimers()
    expect(requests.find((r) => r.path.startsWith('/api/compose'))!.path)
      .toBe('/api/compose?dir=apps%2Fshop&file=docker-compose.yml&file=compose.override.yml&env_file=.env')
    expect(wrapper!.text()).toContain('/mnt/nas：位於服務目錄外')
    expect(wrapper!.text()).not.toContain('/mnt/pg')
    expect(wrapper!.text()).toContain('已有資料庫腳本：pg（PostgreSQL）')
    expect(wrapper!.text()).not.toContain('未儲存')
    button('從 Compose 加入缺少的來源').click()
    await flushPromises()
    expect(wrapper!.text()).toContain('未儲存')
    button('儲存到伺服器').click()
    await flushPromises()
    button('寫入伺服器').click()
    await flushPromises()
    const { content } = requests.find((r) => r.method === 'PUT')!.body as { content: string }
    expect(parse(content)).toMatchObject({
      service: 'shop',
      consistency: { mode: 'live' },
      actions: { backup: { before: [{ name: 'database-backup-pg' }] }, restore: { after: [{ name: 'database-restore-pg' }] } },
      compose: { files: ['docker-compose.yml', 'compose.override.yml'], env_file: '.env' },
      sources: {
        paths: [
          { id: 'compose', path: 'docker-compose.yml' }, { id: 'compose-2', path: 'compose.override.yml' },
          { id: 'config-shop-env', path: '.env' }, { id: 'config-web-app.env', path: 'app.env' },
          { id: 'config-db', path: 'db-config' }, { id: 'config-web-settings.json', path: 'settings.json' },
          { id: 'config-shop-shared.json', path: 'shared.json' },
          { id: 'data-web', path: 'conf/site' }, { id: 'data-db', path: 'data' },
          { id: 'database-dumps', path: 'backup-dumps', required: false },
        ],
        volumes: [
          { id: 'db-data', compose_volume: 'db-data' }, { id: 'shared', name: 'company_shared' },
          { id: 'data', compose_volume: 'data' },
        ],
      },
    })
  }, 20_000) // Renders the whole editor several times; slow on CI.

  it('shows permission commands in a dialog and retries', async () => {
    const path = '/srv/stacks/OpenVAS/backup.yaml'
    const command = 'sudo chmod go-w -- /srv/stacks/OpenVAS'
    let fixed = false
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'OpenVAS', path, exists: true, service: 'openvas', error: null },
      ] } }),
      'GET /api/manifest': () => fixed
        ? { status: 200, body: { path, exists: true, content: 'version: 1\nservice: openvas\nconsistency:\n  mode: files\n', etag: 'm1' } }
        : { status: 400, body: { error: 'control directory is group/world writable: /srv/stacks/OpenVAS', fix_commands: [command] } },
    })
    await mountApp('#/editor/overview')
    wrapper!.findComponent({ name: 'ElSelect' }).vm.$emit('update:modelValue', 'service:OpenVAS')
    await flushPromises()
    button('從伺服器開啟').click()
    await flushPromises()
    expect(document.body.querySelector('.el-message-box')!.textContent).toContain(command)
    fixed = true
    button('重試').click()
    await vi.waitFor(() => expect(requests.filter((r) => r.path.startsWith('/api/manifest?'))).toHaveLength(2))
    await flushPromises()
    expect(wrapper!.find('input[placeholder="minecraft"]').element).toHaveProperty('value', 'openvas')
  })

  it('scans the open service directory on the server', async () => {
    const manifest = 'version: 1\nservice: web\nname: Web\nschedule:\n  cron: "0 3 * * *"\nretention:\n  keep_last: 3\nconsistency:\n  mode: files\nsources:\n  paths:\n    - id: data\n      path: data\n      required: true\n'
    const { requests } = signedInApi({
      'GET /api/manifests': () => ({ status: 200, body: { services_root: '/srv/stacks', manifests: [
        { dir: 'web', path: '/srv/stacks/web/backup.yaml', exists: true, service: 'web', error: null },
      ] } }),
      'GET /api/manifest': () => ({ status: 200, body: { path: '/srv/stacks/web/backup.yaml', exists: true, content: manifest, etag: 'm1' } }),
      'GET /api/inventory': () => ({ status: 200, text: '{"format": "homelab-backup-inventory", "version": 1, "root": "."}\n{"path": "data", "type": "directory"}\n' }),
    })
    await mountApp('#/editor/sources')
    const select = wrapper!.findComponent({ name: 'ElSelect' })
    select.vm.$emit('update:modelValue', 'service:web')
    await flushPromises()
    button('從伺服器開啟').click()
    await flushPromises()
    window.location.hash = '#/editor/sources'
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await flushPromises()
    const sourceId = wrapper!.findAll('.source-card input').at(0)!
    await sourceId.setValue('edited-data')
    button('從伺服器檔案建立').click()
    await flushPromises()
    expect(document.body.textContent).not.toContain('貼上 backupctl inventory 的輸出')
    expect(requests.find((r) => r.path.startsWith('/api/inventory'))!.path).toBe('/api/inventory?dir=web')
    expect(document.body.textContent).toContain('已載入 1 個項目')
    expect(document.body.querySelector('.group-card input')).toHaveProperty('value', 'edited-data')
    button('刪除群組').click()
    await flushPromises()
    expect(button('套用至來源')).toHaveProperty('disabled', true)
    expect(document.body.textContent).toContain('請先新增來源群組')
  })
})
