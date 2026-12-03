// @vitest-environment happy-dom

// Passkeys only: confirming with a passkey (ReauthStep), removing and
// setting the administrator password, the cards and the sign-in page
// without a password, and the destructive and restic confirmations.

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, configureClient } from '../src/api/client'
import type { MFAStatus, PasskeyInfo, SecretFile } from '../src/api/types'
import App from '../src/App.vue'
import LoginView from '../src/components/login/LoginView.vue'
import PasskeysCard from '../src/components/settings/PasskeysCard.vue'
import TwoFactorCard from '../src/components/settings/TwoFactorCard.vue'
import ResticPasswordCard from '../src/components/storage/ResticPasswordCard.vue'
import { createSession, resetSessionForTests, type SessionDeps } from '../src/composables/useSession'
import { confirmMethods, passkeyReauthFailure, reauthLive, trackReauth } from '../src/domain/mfa'
import { base64urlEncode, PasskeyError, requestOptions } from '../src/domain/webauthn'
import { installFakeApi, sessionInfo, signedInApi } from './helpers/fakeApi'

let wrapper: VueWrapper | undefined

beforeEach(() => resetSessionForTests())
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  resetSessionForTests()
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
  document.body.innerHTML = ''
  window.location.hash = ''
})

const REAUTH = '確認身分的管理員密碼'
/** A confirmation window that lives (server and browser clocks agree here). */
const soon = () => new Date(Date.now() + 5 * 60_000).toISOString()

function key(overrides: Partial<PasskeyInfo> = {}): PasskeyInfo {
  return { id: 'key-1', name: 'Laptop', rp_id: 'localhost', created: '2026-11-01T00:00:00Z', last_used: null, ...overrides }
}

function status(overrides: Partial<MFAStatus> = {}): MFAStatus {
  return { password: true, totp: false, totp_enabled_at: null, passkeys: [key()], rp_id: 'localhost', passkey_problem: '', ...overrides }
}

/** Not inside a hidden (closed) dialog. */
function shown(el: Element): boolean {
  for (let node: Element | null = el; node; node = node.parentElement) {
    if ((node as HTMLElement).style?.display === 'none') return false
  }
  return true
}

function button(text: string): HTMLButtonElement {
  const found = [...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === text && shown(b))
  if (!found.length) throw new Error(`no button ${text}`)
  return found[found.length - 1] as HTMLButtonElement
}

function hasButton(text: string): boolean {
  return [...document.body.querySelectorAll('button')].some((b) => b.textContent?.trim() === text && shown(b))
}

function input(label: string): HTMLInputElement | undefined {
  return [...document.body.querySelectorAll<HTMLInputElement>(`input[aria-label="${label}"]`)].filter(shown).at(-1)
}

async function click(text: string): Promise<void> {
  button(text).click()
  await flushPromises()
}

async function fill(label: string, value: string): Promise<void> {
  const el = input(label)
  if (!el) throw new Error(`no input ${label}`)
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

async function submitWith(label: string): Promise<void> {
  input(label)!.closest('form')!.dispatchEvent(new Event('submit'))
  await flushPromises()
}

/** A browser with passkeys; get answers with the assertion of key-1. */
function stubPasskeys() {
  const get = vi.fn(async () => ({
    rawId: new Uint8Array([1, 2, 3]).buffer,
    response: {
      clientDataJSON: new Uint8Array([7]).buffer,
      authenticatorData: new Uint8Array([8]).buffer,
      signature: new Uint8Array([9]).buffer,
    },
  }))
  vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {})
  vi.stubGlobal('navigator', { ...navigator, userAgent: '', credentials: { create: vi.fn(), get } })
  return get
}

const passkeyOptions = {
  'POST /api/reauth/passkey/options': () => ({
    status: 200,
    body: { challenge: 'AAEC', rpId: 'localhost', timeout: 120000, userVerification: 'required', allowCredentials: [{ type: 'public-key', id: 'AQID' }] },
  }),
}
const passkeyOK = {
  ...passkeyOptions,
  'POST /api/reauth/passkey': () => ({ status: 200, body: { reauth_expires_at: soon() } }),
}
const assertion = {
  challenge: 'AAEC', id: 'AQID', client_data_json: base64urlEncode(new Uint8Array([7])), authenticator_data: 'CA', signature: 'CQ',
}

describe('confirmation methods', () => {
  it('offer a passkey only for a passkey of this host name in a supporting browser', () => {
    expect(confirmMethods(status(), true)).toEqual({ password: true, passkey: true, passkeyNote: '' })
    expect(confirmMethods(status({ passkeys: [] }), true)).toEqual({ password: true, passkey: false, passkeyNote: '' })
    expect(confirmMethods(status(), false).passkeyNote).toContain('不支援')

    const elsewhere = confirmMethods(status({ rp_id: 'nas.lan', passkeys: [key({ rp_id: 'backup.lan' })] }), true)
    expect(elsewhere.passkey).toBe(false)
    expect(elsewhere.passkeyNote).toContain('nas.lan')
    expect(elsewhere.passkeyNote).toContain('backup.lan')
    expect(elsewhere.passkeyNote).not.toContain('backupctl web passwd')

    const ip = confirmMethods(status({ password: false, rp_id: '', passkey_problem: 'ip-address' }), true, '8080')
    expect(ip).toMatchObject({ password: false, passkey: false })
    expect(ip.passkeyNote).toContain('http://localhost:8080')
    expect(ip.passkeyNote).toContain('從 localhost 開啟網頁並登入後再確認')
    expect(ip.passkeyNote).toContain('sudo backupctl web passwd')
  })

  it('send the allowed passkeys to the browser as bytes', () => {
    const options = requestOptions({ challenge: 'AA', rpId: 'localhost', timeout: 1, userVerification: 'required', allowCredentials: [{ type: 'public-key', id: 'AQID' }] })
    expect(options.allowCredentials).toHaveLength(1)
    expect([...(options.allowCredentials![0]!.id as Uint8Array)]).toEqual([1, 2, 3])
    expect('allowCredentials' in requestOptions({ challenge: 'AA', rpId: 'localhost', timeout: 1, userVerification: 'required' })).toBe(false)
  })

  it('explain failed passkey confirmations', () => {
    expect(passkeyReauthFailure(new PasskeyError('cancelled', true))).toBe('')
    expect(passkeyReauthFailure(new ApiError(403, 'the passkey was refused: bad signature'))).toContain('Passkey 確認失敗')
    expect(passkeyReauthFailure(new ApiError(401, 'the session has ended; sign in again'))).toBe('')
    expect(passkeyReauthFailure(new ApiError(409, 'the passkey request has expired; try again'))).toContain('逾時')
    expect(passkeyReauthFailure(new ApiError(409, 'no passkey is registered for this host name'))).toBe('這個主機名稱沒有註冊的 passkey')
    expect(passkeyReauthFailure(new ApiError(409, 'x', null, [], null, { passkey_problem: 'insecure' }))).toContain('HTTPS')
    expect(passkeyReauthFailure(new ApiError(429, 'too many', 12))).toContain('12 秒')
  })
})

describe('the confirmation window', () => {
  it('follows SessionInfo.reauth_expires_at on the server clock', async () => {
    const ahead = 10 * 60_000 // the browser's clock is ten minutes ahead
    let answer = sessionInfo()
    const deps: SessionDeps = {
      request: (async () => answer) as unknown as SessionDeps['request'],
      now: () => Date.now() + ahead,
      setInterval: () => 1,
      clearInterval: () => {},
      events: new EventTarget(),
    }
    const session = createSession(deps)
    const server = Date.now()
    answer = sessionInfo({ now: new Date(server).toISOString(), reauth_expires_at: new Date(server + 2 * 60_000).toISOString() })
    await session.restore()
    expect(reauthLive(deps.now())).toBe(true)
    expect(reauthLive(deps.now() + 2 * 60_000)).toBe(false)

    answer = sessionInfo({ now: new Date(server).toISOString() })
    await session.refresh()
    expect(reauthLive(deps.now())).toBe(false)
    session.dispose()
  })
})

describe('ReauthStep with a passkey', () => {
  function mountPasskeys(s: MFAStatus) {
    return mount(PasskeysCard, { attachTo: document.body, props: { status: s }, global: { plugins: [ElementPlus] } })
  }

  it('confirms with a passkey of this host name instead of the password', async () => {
    const get = stubPasskeys()
    const two = status({ passkeys: [key(), key({ id: 'key-2', name: 'Phone' })] })
    const { requests } = installFakeApi({
      ...passkeyOK,
      'GET /api/mfa': () => ({ status: 200, body: two }),
      'POST /api/mfa/passkeys/key-2/remove': () => ({ status: 204 }),
    })
    wrapper = mountPasskeys(two)
    await click('移除')
    expect(input(REAUTH)).toBeTruthy()
    await click('使用 Passkey 確認')
    expect(get).toHaveBeenCalledOnce()
    const options = (get.mock.calls[0] as unknown as [CredentialRequestOptions])[0].publicKey!
    expect([...(options.allowCredentials![0]!.id as Uint8Array)]).toEqual([1, 2, 3])
    expect(requests.find((r) => r.path === '/api/reauth/passkey/options')?.body).toBeUndefined()
    expect(requests.find((r) => r.path === '/api/reauth/passkey')?.body).toEqual(assertion)
    expect(requests.some((r) => r.path === '/api/reauth')).toBe(false)
    await click('確認移除')
    expect(requests.at(-1)).toMatchObject({ path: '/api/mfa/passkeys/key-2/remove' })
  })

  it('a refused passkey (403) shows a message and keeps the browser signed in', async () => {
    stubPasskeys()
    const onUnauthorized = vi.fn()
    configureClient({ csrf: () => 'tok', onUnauthorized })
    const { requests } = installFakeApi({
      ...passkeyOptions,
      'GET /api/mfa': () => ({ status: 200, body: status() }),
      'POST /api/reauth/passkey': () => ({ status: 403, body: { error: 'this passkey is not registered here' } }),
    })
    wrapper = mountPasskeys(status({ passkeys: [key(), key({ id: 'key-2' })] }))
    await click('移除')
    await click('使用 Passkey 確認')
    expect(document.body.textContent).toContain('Passkey 確認失敗')
    expect(onUnauthorized).not.toHaveBeenCalled()
    expect(requests.at(-1)!.path).toBe('/api/reauth/passkey')
    expect(input(REAUTH)).toBeTruthy()
    expect(reauthLive()).toBe(false)
  })

  it('skips the confirmation while the window lives', async () => {
    trackReauth(soon())
    const { requests } = installFakeApi({ 'POST /api/mfa/passkeys/key-2/remove': () => ({ status: 204 }) })
    wrapper = mountPasskeys(status({ passkeys: [key(), key({ id: 'key-2' })] }))
    await click('移除')
    expect(input(REAUTH)).toBeUndefined()
    await click('確認移除')
    expect(requests.map((r) => r.path)).toEqual(['/api/mfa/passkeys/key-2/remove'])
  })

  it('without a password offers only the passkey, and says where to confirm when none works here', async () => {
    stubPasskeys()
    let mfa = status({ password: false, passkeys: [key(), key({ id: 'key-2' })] })
    installFakeApi({ 'GET /api/mfa': () => ({ status: 200, body: mfa }) })
    wrapper = mountPasskeys(mfa)
    await click('移除')
    expect(input(REAUTH)).toBeUndefined()
    expect(hasButton('繼續')).toBe(false)
    expect(button('使用 Passkey 確認')).toBeTruthy()
    expect(document.body.textContent).toContain('目前沒有設定管理員密碼，請使用 passkey 確認身分')
    await click('取消')
    wrapper.unmount()

    mfa = status({ password: false, rp_id: 'nas.lan', passkeys: [key({ rp_id: 'backup.lan' }), key({ id: 'key-2', rp_id: 'backup.lan' })] })
    wrapper = mountPasskeys(mfa)
    await click('移除')
    expect(hasButton('使用 Passkey 確認')).toBe(false)
    expect(input(REAUTH)).toBeUndefined()
    expect(document.body.textContent).toContain('請改從 backup.lan 開啟網頁並登入後再確認')
  })
})

describe('cards without a password', () => {
  it('TwoFactorCard cannot be enabled and says why', () => {
    installFakeApi({})
    wrapper = mount(TwoFactorCard, { attachTo: document.body, props: { enabled: false, enabledAt: null, passwordSet: false }, global: { plugins: [ElementPlus] } })
    expect(button('啟用').disabled).toBe(true)
    expect(wrapper.text()).toContain('密碼之後的第二步')
  })

  it('PasskeysCard keeps the last passkey', () => {
    installFakeApi({})
    wrapper = mount(PasskeysCard, { attachTo: document.body, props: { status: status({ password: false }) }, global: { plugins: [ElementPlus] } })
    expect(button('移除').disabled).toBe(true)
    expect(wrapper.text()).toContain('不能移除最後一個 passkey')
    wrapper.unmount()
    wrapper = mount(PasskeysCard, { attachTo: document.body, props: { status: status() }, global: { plugins: [ElementPlus] } })
    expect(button('移除').disabled).toBe(false)
  })
})

describe('the administrator password card', () => {
  async function mountSettings(): Promise<void> {
    window.location.hash = '#/settings'
    wrapper = mount(App, { attachTo: document.body, global: { plugins: [ElementPlus] } })
    await flushPromises()
  }

  it('offers 移除密碼 only with a passkey; removing it adopts the new session', async () => {
    let mfa = status({ passkeys: [] })
    const { requests } = signedInApi({
      'GET /api/mfa': () => ({ status: 200, body: mfa }),
      'POST /api/reauth': () => ({ status: 200, body: { reauth_expires_at: soon() } }),
      'POST /api/password/remove': () => {
        mfa = status({ password: false, totp: false })
        return { status: 200, body: sessionInfo({ csrf: 'after-remove' }) }
      },
    })
    await mountSettings()
    expect(hasButton('變更密碼')).toBe(true)
    expect(hasButton('移除密碼')).toBe(false)
    wrapper!.unmount()

    mfa = status({ rp_id: 'nas.lan', passkeys: [key({ rp_id: 'backup.lan' })] })
    await mountSettings()
    expect(hasButton('移除密碼')).toBe(false)
    expect(wrapper!.text()).toContain('這個主機名稱（nas.lan）沒有註冊的 passkey')
    expect(wrapper!.text()).toContain('請從 backup.lan 開啟網頁移除')
    wrapper!.unmount()

    mfa = status({ totp: true, totp_enabled_at: '2026-12-01T00:00:00Z' })
    await mountSettings()
    await click('移除密碼')
    await fill(REAUTH, 'admin pw')
    await submitWith(REAUTH)
    const text = document.body.textContent ?? ''
    expect(text).toContain('只能用已註冊的 passkey 登入')
    expect(text).toContain('兩步驟驗證（驗證器 App）會一併關閉')
    expect(text).toContain('sudo backupctl web passwd')
    await click('確認移除')
    const removal = requests.find((r) => r.path === '/api/password/remove')!
    expect(removal).toMatchObject({ method: 'POST', body: undefined, headers: { 'X-CSRF-Token': 'csrf-token' } })
    expect(hasButton('設定密碼')).toBe(true)
    expect(hasButton('移除密碼')).toBe(false)
    expect(wrapper!.text()).toContain('未設定')

    await click('登出')
    expect(requests.find((r) => r.path === '/api/logout')!.headers['X-CSRF-Token']).toBe('after-remove')
  })

  it('sets a password again after confirming with a passkey', async () => {
    stubPasskeys()
    let mfa = status({ password: false })
    const { requests } = signedInApi({
      ...passkeyOK,
      'GET /api/mfa': () => ({ status: 200, body: mfa }),
      'POST /api/password': () => {
        mfa = status()
        return { status: 200, body: sessionInfo({ csrf: 'after-set' }) }
      },
    })
    await mountSettings()
    expect(button('啟用').disabled).toBe(true)
    await click('設定密碼')
    expect(input(REAUTH)).toBeUndefined()
    await click('使用 Passkey 確認')
    expect(input('新密碼')).toBeTruthy()
    await fill('新密碼', 'a brand new password')
    await fill('再輸入一次新密碼', 'a brand new password')
    await submitWith('新密碼')
    expect(requests.find((r) => r.path === '/api/password')!.body).toEqual({ new: 'a brand new password' })
    expect(hasButton('變更密碼')).toBe(true)
    expect(button('啟用').disabled).toBe(false)
  })
})

describe('LoginView without a password', () => {
  function mountLogin() {
    const props = {
      notice: '',
      login: vi.fn(async () => ({ secondFactor: null })),
      loginTotp: vi.fn(async () => {}),
      loginPasskey: vi.fn(async () => {}),
    }
    wrapper = mount(LoginView, { attachTo: document.body, props, global: { plugins: [ElementPlus] } })
    return props
  }

  it('offers only the passkey', async () => {
    stubPasskeys()
    installFakeApi({ 'GET /api/login/methods': () => ({ status: 200, body: { passkey: true, password: false } }) })
    const props = mountLogin()
    await flushPromises()
    expect(input('管理員密碼')).toBeUndefined()
    expect(hasButton('登入')).toBe(false)
    await click('使用 Passkey 登入')
    expect(props.loginPasskey).toHaveBeenCalledOnce()
  })

  it('explains the recovery when no passkey works on this host name', async () => {
    stubPasskeys()
    installFakeApi({ 'GET /api/login/methods': () => ({ status: 200, body: { passkey: false, password: false } }) })
    mountLogin()
    await flushPromises()
    expect(hasButton('使用 Passkey 登入')).toBe(false)
    expect(document.body.textContent).toContain('這個主機名稱沒有可用的 passkey')
    expect(document.body.textContent).toContain('sudo backupctl web passwd')
  })

  it('switches to the passkey when the password was removed meanwhile', async () => {
    stubPasskeys()
    installFakeApi({ 'GET /api/login/methods': () => ({ status: 200, body: { passkey: true, password: true } }) })
    const login = vi.fn(async () => {
      throw new ApiError(503, 'no administrator password is set', null, [], null, { no_password: true })
    })
    wrapper = mount(LoginView, {
      attachTo: document.body,
      props: { notice: '', login, loginTotp: vi.fn(async () => {}), loginPasskey: vi.fn(async () => {}) },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    await fill('管理員密碼', 'old password')
    await submitWith('管理員密碼')
    expect(input('管理員密碼')).toBeUndefined()
    expect(document.body.textContent).toContain('只能用 passkey 登入')
  })
})

describe('the restic password', () => {
  const file: SecretFile = {
    field: 'password_file', path: '/etc/homelab-backup/restic-password', exists: true, version: 'v1', modified_at: null, error: null,
  }

  function setPasswords(value: string): void {
    for (const el of document.body.querySelectorAll<HTMLInputElement>('section input[type="password"]')) {
      el.value = value
      el.dispatchEvent(new Event('input'))
    }
  }

  it('is written without the admin password while the window lives', async () => {
    trackReauth(soon())
    const { requests } = installFakeApi({
      'PUT /api/storage/restic-password': () => ({ status: 200, body: { path: file.path, version: 'v2', modified_at: null } }),
    })
    wrapper = mount(ResticPasswordCard, { attachTo: document.body, props: { file }, global: { plugins: [ElementPlus] } })
    expect(document.body.textContent).not.toContain('管理員密碼')
    setPasswords('restic secret')
    await flushPromises()
    await click('取代密碼檔')
    expect(requests).toHaveLength(1)
    expect(requests[0]).toMatchObject({ body: { admin_password: '', password: 'restic secret' }, headers: { 'If-Match': '"v1"' } })
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })

  it('asks for the identity first when the window has passed, and again when the server says so', async () => {
    stubPasskeys()
    let live = false
    const { requests } = installFakeApi({
      ...passkeyOptions,
      'GET /api/mfa': () => ({ status: 200, body: status() }),
      'POST /api/reauth/passkey': () => {
        live = true
        return { status: 200, body: { reauth_expires_at: soon() } }
      },
      'PUT /api/storage/restic-password': () => live
        ? { status: 200, body: { path: file.path, version: 'v2', modified_at: null } }
        : { status: 403, body: { error: 'confirm your password first', reauth_required: true } },
    })
    wrapper = mount(ResticPasswordCard, { attachTo: document.body, props: { file }, global: { plugins: [ElementPlus] } })
    setPasswords('restic secret')
    await flushPromises()
    const writes = () => requests.filter((r) => r.path === '/api/storage/restic-password')
    await click('取代密碼檔')
    expect(writes()).toHaveLength(0)
    expect(input(REAUTH)).toBeTruthy()
    await click('使用 Passkey 確認')
    expect(writes()).toHaveLength(1)
    expect(writes()[0]!.body).toEqual({ admin_password: '', password: 'restic secret' })
    expect(wrapper.emitted('changed')).toHaveLength(1)

    // the browser thinks the window lives, the server disagrees
    live = false
    setPasswords('another secret')
    await flushPromises()
    await click('取代密碼檔')
    expect(writes()).toHaveLength(2)
    expect(input(REAUTH)).toBeTruthy()
    await click('使用 Passkey 確認')
    expect(writes()).toHaveLength(3)
    expect(writes()[2]!.body).toEqual({ admin_password: '', password: 'another secret' })
    expect(wrapper.emitted('changed')).toHaveLength(2)
  })
})
