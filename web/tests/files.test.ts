import { afterEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import { ApiError, apiRequest, apiRequestWithETag, apiText, configureClient } from '../src/api/client'
import type { FileDoc } from '../src/api/types'
import { useFileSave, type ServerSource } from '../src/composables/useFileSave'
import { classifySaveError, formatLockHolder, hasComments, lineDiff, saveFile, waitForLockFree } from '../src/domain/files'
import { taskErrorText, timerErrorText } from '../src/domain/tasks'
import { secretErrorText } from '../src/components/storage/secretError'
import { dashboardFixture, installFakeApi } from './helpers/fakeApi'

afterEach(() => {
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
})

function doc(content: string, etag: string): FileDoc {
  return { path: '/etc/homelab-backup/config.yaml', exists: true, content, etag }
}

describe('client: If-Match, ETag, problems and text', () => {
  it('sends If-Match quoted and reads the ETag', async () => {
    const { requests } = installFakeApi({
      'PUT /api/config': () => ({ status: 200, body: doc('a: 1\n', 'new'), headers: { ETag: '"new"' } }),
    })
    const { data, etag } = await apiRequestWithETag<FileDoc>('/api/config', { method: 'PUT', body: { content: 'a: 1\n' }, ifMatch: 'old' })
    expect(requests[0].headers['If-Match']).toBe('"old"')
    expect(etag).toBe('new')
    expect(data.etag).toBe('new')
  })

  it('keeps 422 problems and the 412 ETag on ApiError', async () => {
    installFakeApi({
      'PUT /api/config': () => ({ status: 422, body: { error: 'the file is not valid', problems: ['repository is required'] } }),
      'PUT /api/manifest': () => ({ status: 412, body: { error: 'changed' }, headers: { ETag: '"current"' } }),
    })
    const invalid = (await apiRequest('/api/config', { method: 'PUT' }).catch((e: unknown) => e)) as ApiError
    expect(invalid.problems).toEqual(['repository is required'])
    const stale = (await apiRequest('/api/manifest?dir=a', { method: 'PUT' }).catch((e: unknown) => e)) as ApiError
    expect(stale.status).toBe(412)
    expect(stale.etag).toBe('current')
  })

  it('a 403 does not end the session; only 401 does', async () => {
    const onUnauthorized = vi.fn()
    configureClient({ csrf: () => 't', onUnauthorized })
    installFakeApi({ 'POST /api/password': () => ({ status: 403, body: { error: 'wrong password' } }) })
    await expect(apiRequest('/api/password', { method: 'POST' })).rejects.toMatchObject({ status: 403 })
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('returns text bodies', async () => {
    installFakeApi({ 'GET /api/inventory': () => ({ status: 200, text: '{"format": "x"}\n' }) })
    await expect(apiText('/api/inventory?dir=app')).resolves.toBe('{"format": "x"}\n')
  })
})

describe('save outcomes', () => {
  it('classifies the write errors', () => {
    expect(classifySaveError(new ApiError(412, 'changed', null, [], 'cur'))).toEqual({ kind: 'stale', message: 'changed', current: 'cur' })
    expect(classifySaveError(new ApiError(422, 'bad', null, ['x']))).toEqual({ kind: 'invalid', message: 'bad', problems: ['x'] })
    expect(classifySaveError(new ApiError(409, 'a backup is running')).kind).toBe('other')
    expect(classifySaveError(new ApiError(409, 'another conflict'))).toEqual({ kind: 'other', message: 'another conflict' })
    expect(
      classifySaveError(
        new ApiError(409, 'a backup is running', null, [], null, {
          lock_busy: true,
          lock: { pid: 4242, started: '2026-12-03T11:00:00Z' },
        }),
      ),
    ).toEqual({
      kind: 'locked',
      message: 'a backup is running',
      lock: { pid: 4242, started: '2026-12-03T11:00:00Z' },
    })
    expect(formatLockHolder({ pid: 4242, started: '' })).toBe('（PID 4242）')
    expect(formatLockHolder({ pid: 0, started: '' })).toBe('')
    expect(classifySaveError(new ApiError(401, 'gone')).kind).toBe('signed-out')
    expect(classifySaveError(new Error('boom'))).toEqual({ kind: 'other', message: 'boom' })
  })

  it('waits for the global lock with poll requests', async () => {
    let calls = 0
    const sleep = vi.fn(async () => {})
    const free = await waitForLockFree(10, {
      dashboard: async () => dashboardFixture({ lock: ++calls < 3 ? { pid: 1, started: 'x' } : null }),
      sleep,
    })
    expect(free).toBe(true)
    expect(calls).toBe(3)
    expect(sleep).toHaveBeenCalledTimes(2)
    let cancelled = false
    const stopped = waitForLockFree(10, {
      dashboard: async () => dashboardFixture({ lock: { pid: 1, started: 'x' } }),
      sleep: async () => {
        cancelled = true
      },
      cancelled: () => cancelled,
    })
    await expect(stopped).resolves.toBe(false)
  })

  it('polls the dashboard with X-HB-Poll', async () => {
    const { requests } = installFakeApi({ 'GET /api/dashboard': () => ({ status: 200, body: dashboardFixture() }) })
    await waitForLockFree()
    expect(requests[0].headers['X-HB-Poll']).toBe('1')
  })

  it('diffs lines and spots comments', () => {
    expect(lineDiff('a\nb\nc\n', 'a\nc\nd\n')).toEqual([
      { type: 'same', text: 'a' },
      { type: 'remove', text: 'b' },
      { type: 'same', text: 'c' },
      { type: 'add', text: 'd' },
    ])
    expect(lineDiff('', 'x\n')).toEqual([{ type: 'add', text: 'x' }])
    expect(hasComments('a: 1 # why\n')).toBe(true)
    expect(hasComments('# head\na: 1\n')).toBe(true)
    expect(hasComments('url: "http://x#y"\n')).toBe(false)
  })

  it('saveFile sends the content with If-Match', async () => {
    const { requests } = installFakeApi({ 'PUT /api/manifest': () => ({ status: 200, body: doc('x', 'e2') }) })
    await saveFile({ kind: 'service', dir: 'apps/web' }, 'x', 'absent')
    expect(requests[0].path).toBe('/api/manifest?dir=apps%2Fweb')
    expect(requests[0].headers['If-Match']).toBe('"absent"')
    expect(requests[0].body).toEqual({ content: 'x' })
  })
})

describe('useFileSave', () => {
  function setup() {
    const source = ref<ServerSource | null>({
      target: { kind: 'global' }, etag: 'e1', content: '# old\na: 1\n', exists: true, baseline: 'a: 1\n',
    })
    const yaml = ref('a: 2\n')
    return { source, yaml }
  }

  it('adopts the new version after a save', async () => {
    const { source, yaml } = setup()
    const save = vi.fn(async () => doc('a: 2\n', 'e2'))
    const s = useFileSave(source, yaml, { save })
    expect(await s.save()).toBe(true)
    expect(save).toHaveBeenCalledWith({ kind: 'global' }, 'a: 2\n', 'e1')
    expect(source.value).toMatchObject({ etag: 'e2', content: 'a: 2\n', baseline: 'a: 2\n' })
  })

  it('keeps the draft on 412 and rebases on the current version', async () => {
    const { source, yaml } = setup()
    const s = useFileSave(source, yaml, {
      save: async () => {
        throw new ApiError(412, 'changed', null, [], 'e9')
      },
      load: async () => doc('a: 9\n', 'e9'),
    })
    expect(await s.save()).toBe(false)
    expect(s.failure.value?.kind).toBe('stale')
    await s.rebase()
    expect(yaml.value).toBe('a: 2\n')
    expect(source.value).toMatchObject({ etag: 'e9', content: 'a: 9\n', baseline: 'a: 1\n' })
    expect(s.failure.value).toBeNull()
  })

  it('retries a 409 with the same If-Match once the lock is free', async () => {
    const { source, yaml } = setup()
    const save = vi.fn()
      .mockRejectedValueOnce(new ApiError(409, 'busy', null, [], null, { lock_busy: true }))
      .mockResolvedValueOnce(doc('a: 2\n', 'e2'))
    const wait = vi.fn(async () => true)
    const s = useFileSave(source, yaml, { save, wait })
    expect(await s.save()).toBe(false)
    expect(s.failure.value?.kind).toBe('locked')
    expect(await s.saveWhenUnlocked()).toBe(true)
    expect(save.mock.calls.map((c) => c[2])).toEqual(['e1', 'e1'])
    expect(s.waiting.value).toBe(false)
  })
})

describe('error helpers', () => {
  it('classifies secretErrorText 409 variants accurately', () => {
    expect(
      secretErrorText(
        new ApiError(409, 'busy', null, [], null, {
          lock_busy: true,
          lock: { pid: 4242, started: '' },
        }),
      ),
    ).toBe('備份、檢查或維護正在執行（PID 4242），請稍後再試。')
    expect(secretErrorText(new ApiError(409, 'rclone_config is not set in config.yaml'))).toContain('設定編輯器')
    expect(secretErrorText(new ApiError(409, 'no password', null, [], null, { no_password: true }))).toContain('passkey')
    expect(secretErrorText(new ApiError(409, 'some other 409'))).toBe('some other 409')
  })

  it('formats taskErrorText and timerErrorText without misreporting lock errors', () => {
    expect(taskErrorText(new ApiError(401, 'expired'))).toBe('')
    expect(taskErrorText(new ApiError(409, 'task T is still running'))).toBe('目前無法啟動任務：task T is still running')
    expect(timerErrorText(new ApiError(401, 'expired'))).toBe('')
    expect(timerErrorText(new ApiError(409, 'run a backup successfully first (a manual backup task)'))).toBe(
      '請先手動成功執行一次備份，再啟用備份排程。',
    )
    expect(timerErrorText(new ApiError(409, 'other timer error'))).toBe('other timer error')
  })
})
