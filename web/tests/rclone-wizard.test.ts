// @vitest-environment happy-dom

import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { ApiError } from '../src/api/client'
import type { RcloneWizardQuestion, RcloneWizardStep } from '../src/api/types'
import RcloneWizardDialog from '../src/components/storage/RcloneWizardDialog.vue'
import {
  answerKind,
  answerProblem,
  callbackProblem,
  currentWizard,
  defaultAnswer,
  finishWizard,
  hasDefault,
  remoteNameProblem,
  waitsForLogin,
  wizardErrorText,
} from '../src/domain/rcloneWizard'
import { installFakeApi } from './helpers/fakeApi'

function question(overrides: Partial<RcloneWizardQuestion> = {}): RcloneWizardQuestion {
  return {
    name: 'client_id', help: 'OAuth Client Id.', default: '', examples: [], exclusive: false, required: false,
    password: false, sensitive: false, advanced: false, type: 'string', ...overrides,
  }
}

function step(overrides: Partial<RcloneWizardStep> = {}): RcloneWizardStep {
  return { name: 'od', backend: 'onedrive', state: 's1', question: question(), error: '', login_url: null, callback_url: null, done: false, keys: [], ...overrides }
}

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

describe('rclone wizard helpers', () => {
  it('validates remote names like the server', () => {
    for (const ok of ['onedrive', 'a', 'my drive', 'x-', 'a.b+c@d_e', '雲端']) expect(remoteNameProblem(ok)).toBe('')
    for (const bad of ['', '-x', ' x', 'x ', 'a:b', 'a/b', 'a[b]']) expect(remoteNameProblem(bad)).not.toBe('')
  })

  it('starts each question with its default, never a password', () => {
    expect(defaultAnswer(question({ default: 'abc' }))).toBe('abc')
    expect(defaultAnswer(question({ default: 'secret', password: true }))).toBe('')
    expect(defaultAnswer(question({ type: 'bool', default: 'False' }))).toBe('false')
    expect(defaultAnswer(question({ type: 'bool', default: '' }))).toBe('')
    expect(hasDefault(question({ default: 'x' }))).toBe(true)
    expect(hasDefault(question({ default: 'x', password: true }))).toBe(false)
    expect(hasDefault(question())).toBe(false)
  })

  it('picks the input for a question', () => {
    expect(answerKind(question({ type: 'bool', examples: [{ value: 'true', help: '' }] }))).toBe('bool')
    expect(answerKind(question({ password: true }))).toBe('password')
    expect(answerKind(question({ exclusive: true, examples: [{ value: 'global', help: '' }] }))).toBe('choice')
    expect(answerKind(question({ exclusive: true }))).toBe('text')
    expect(answerKind(question({ examples: [{ value: 'x', help: '' }] }))).toBe('text')
  })

  it('checks answers before sending them', () => {
    expect(answerProblem(question(), '')).toBe('')
    expect(answerProblem(question({ required: true }), '')).not.toBe('')
    expect(answerProblem(question(), 'a\nb')).not.toBe('')
    expect(answerProblem(question({ type: 'bool' }), 'yes')).not.toBe('')
    expect(answerProblem(question({ type: 'bool' }), 'true')).toBe('')
  })

  it('recognises the login step and the address it ends on', () => {
    expect(waitsForLogin(step({ question: question({ name: 'config_token' }), login_url: 'https://login', callback_url: 'http://localhost:53682/' }))).toBe(true)
    expect(waitsForLogin(step({ question: question({ name: 'config_token' }) }))).toBe(false)
    const cb = 'http://localhost:53682/'
    expect(callbackProblem('http://localhost:53682/?state=x&code=y', cb)).toBe('')
    expect(callbackProblem(' http://127.0.0.1:53682?code=y ', cb)).toBe('')
    expect(callbackProblem('https://localhost:53682/?code=y', cb)).not.toBe('')
    expect(callbackProblem('http://localhost:53682/auth?code=y', cb)).not.toBe('')
    expect(callbackProblem('http://localhost:53683/?code=y', cb)).not.toBe('')
    // A different redirect from a newer rclone is followed.
    expect(callbackProblem('http://localhost:41000/oauth?code=y', 'http://127.0.0.1:41000/oauth')).toBe('')
    expect(callbackProblem('', cb)).not.toBe('')
  })

  it('explains server errors', () => {
    expect(wizardErrorText(new ApiError(401, 'x'))).toBe('')
    expect(wizardErrorText(new ApiError(409, 'rclone_config is not set in config.yaml; set it there first'))).toContain('rclone_config')
    expect(wizardErrorText(new ApiError(409, 'a backup, check or maintenance is running and reads this file; try again when it has finished', null, [], null, { lock_busy: true }))).toContain('備份')
    expect(wizardErrorText(new ApiError(409, 'rclone is not waiting for a login'))).toContain('沒有在等待登入')
    expect(wizardErrorText(new ApiError(503, 'the configuration cannot be loaded: boom'))).toContain('全域設定')
    expect(wizardErrorText(new ApiError(503, 'cannot start rclone'))).toContain('貼上')
    expect(wizardErrorText(new ApiError(422, 'bad name'))).toBe('bad name')
  })

  it('treats a missing wizard as none and finishes with If-Match', async () => {
    const { requests } = installFakeApi({
      'GET /api/rclone/wizard': () => ({ status: 404, body: { error: 'no rclone wizard is running; start one' } }),
      'POST /api/rclone/wizard/finish': () => ({ status: 200, body: { path: '/r.conf', version: 'v2', modified_at: null } }),
    })
    expect(await currentWizard()).toBeNull()
    expect(await finishWizard('v1')).toMatchObject({ version: 'v2' })
    expect(requests[1].headers['If-Match']).toBe('"v1"')
  })
})

function button(text: string): HTMLButtonElement {
  const found = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.trim() === text)
  if (!found) throw new Error(`no button ${text}`)
  return found
}

function input(label: string): HTMLInputElement {
  const found = document.body.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)
  if (!found) throw new Error(`no input ${label}`)
  return found
}

async function type(el: HTMLInputElement, value: string): Promise<void> {
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

describe('rclone wizard dialog', () => {
  it('resumes, answers, logs in and writes the remote', async () => {
    const login = step({ state: 's2', question: question({ name: 'config_token', help: 'token' }), login_url: 'https://login.example/auth', callback_url: 'http://localhost:53682/' })
    const done = step({ state: '', question: null, done: true, keys: ['drive_id', 'token', 'type'] })
    const { requests } = installFakeApi({
      'GET /api/rclone/providers': () => ({ status: 200, body: [{ name: 'onedrive', description: 'Microsoft OneDrive' }] }),
      'GET /api/rclone/wizard': () => ({ status: 200, body: step({ question: question({ default: 'abc' }) }) }),
      'POST /api/rclone/wizard/answer': () => ({ status: 200, body: login }),
      'POST /api/rclone/wizard/callback': () => ({ status: 200, body: done }),
      'POST /api/rclone/wizard/finish': () => ({ status: 200, body: { path: '/r.conf', version: 'v2', modified_at: null } }),
    })
    wrapper = mount(RcloneWizardDialog, {
      attachTo: document.body,
      props: { modelValue: true, version: 'v1', remotes: [{ name: 'od', type: 'onedrive' }] },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(document.body.textContent).toContain('client_id')
    expect(input('答案').value).toBe('abc')

    button('使用預設值').click()
    await flushPromises()
    expect(requests.find((r) => r.path === '/api/rclone/wizard/answer')?.body).toEqual({ state: 's1', result: 'abc' })
    const link = document.body.querySelector<HTMLAnchorElement>('a[href="https://login.example/auth"]')
    expect(link?.target).toBe('_blank')
    expect(link?.rel).toBe('noopener noreferrer')

    await type(input('登入後的完整位址'), 'http://localhost:53682/?state=x&code=y')
    button('完成登入').click()
    await flushPromises()
    expect(requests.find((r) => r.path === '/api/rclone/wizard/callback')?.body).toEqual({ url: 'http://localhost:53682/?state=x&code=y' })
    expect(document.body.textContent).toContain('drive_id、token、type')
    expect(document.body.textContent).toContain('將取代既有的 remote')

    button('寫入 rclone.conf').click()
    await flushPromises()
    expect(requests.find((r) => r.path === '/api/rclone/wizard/finish')?.headers['If-Match']).toBe('"v1"')
    expect(wrapper.emitted('changed')).toHaveLength(1)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([false])
  })

  it('reloads storage when rclone.conf changed underneath', async () => {
    installFakeApi({
      'GET /api/rclone/providers': () => ({ status: 200, body: [] }),
      'GET /api/rclone/wizard': () => ({ status: 200, body: step({ state: '', question: null, done: true, keys: ['type'] }) }),
      'POST /api/rclone/wizard/finish': () => ({ status: 412, body: { error: 'stale' }, headers: { ETag: '"v9"' } }),
    })
    wrapper = mount(RcloneWizardDialog, {
      attachTo: document.body,
      props: { modelValue: true, version: 'v1', remotes: [] },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    button('寫入 rclone.conf').click()
    await flushPromises()
    expect(wrapper.emitted('changed')).toHaveLength(1)
    expect(document.body.textContent).toContain('請再按一次寫入')
  })

  function mountDialog() {
    wrapper = mount(RcloneWizardDialog, {
      attachTo: document.body,
      props: { modelValue: true, version: 'v1', remotes: [] },
      global: { plugins: [ElementPlus] },
    })
  }

  it('reloads the step when another tab moved the wizard on', async () => {
    let current = step({ question: question({ default: 'abc' }) })
    const { requests } = installFakeApi({
      'GET /api/rclone/providers': () => ({ status: 200, body: [] }),
      'GET /api/rclone/wizard': () => ({ status: 200, body: current }),
      'POST /api/rclone/wizard/answer': () => {
        current = step({ state: 's5', question: question({ name: 'region' }) })
        return { status: 409, body: { error: 'the wizard has moved on (another browser tab?); reload it' } }
      },
    })
    mountDialog()
    await flushPromises()
    button('下一步').click()
    await flushPromises()
    expect(requests.filter((r) => r.method === 'GET' && r.path === '/api/rclone/wizard')).toHaveLength(2)
    expect(document.body.textContent).toContain('region')
    expect(document.body.textContent).toContain('其他分頁')
  })

  it('fetches the new login link when rclone could not get a token', async () => {
    let link = 'https://login.example/1'
    const { requests } = installFakeApi({
      'GET /api/rclone/providers': () => ({ status: 200, body: [] }),
      'GET /api/rclone/wizard': () => ({ status: 200, body: step({ question: question({ name: 'config_token' }), login_url: link, callback_url: 'http://localhost:53682/' }) }),
      'POST /api/rclone/wizard/callback': () => {
        link = 'https://login.example/2'
        return { status: 502, body: { error: 'rclone could not get a token: expired' } }
      },
    })
    mountDialog()
    await flushPromises()
    await type(input('登入後的完整位址'), 'http://localhost:53682/?state=x&code=y')
    button('完成登入').click()
    await flushPromises()
    expect(requests.filter((r) => r.method === 'GET' && r.path === '/api/rclone/wizard')).toHaveLength(2)
    expect(document.body.querySelector('a[href="https://login.example/2"]')).not.toBeNull()
    expect(document.body.textContent).toContain('could not get a token')
  })

  it('ends the server wizard on cancel, also after starting over', async () => {
    const { requests } = installFakeApi({
      'GET /api/rclone/providers': () => ({ status: 200, body: [] }),
      'GET /api/rclone/wizard': () => ({ status: 200, body: step() }),
      'DELETE /api/rclone/wizard': () => ({ status: 204 }),
    })
    mountDialog()
    await flushPromises()
    button('重新開始').click()
    await flushPromises()
    button('取消精靈').click()
    await flushPromises()
    expect(requests.some((r) => r.method === 'DELETE' && r.path === '/api/rclone/wizard')).toBe(true)
    expect(wrapper!.emitted('update:modelValue')?.at(-1)).toEqual([false])
  })
})
