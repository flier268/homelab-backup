// @vitest-environment happy-dom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, configureClient } from '../src/api/client'
import type { MFAStatus } from '../src/api/types'
import LoginView from '../src/components/login/LoginView.vue'
import PasskeysCard from '../src/components/settings/PasskeysCard.vue'
import TwoFactorCard from '../src/components/settings/TwoFactorCard.vue'
import { forgetReauth } from '../src/domain/mfa'
import { base64urlEncode } from '../src/domain/webauthn'
import { installFakeApi } from './helpers/fakeApi'


/** A confirmation window that has already passed: every dialog asks again. */
const PASSED = '2000-01-01T00:05:00Z'

let wrapper: VueWrapper | undefined

afterEach(() => {
  forgetReauth()
  wrapper?.unmount()
  wrapper = undefined
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
  document.body.innerHTML = ''
})

/** Not inside a hidden (closed) dialog. */
function shown(el: Element): boolean {
  for (let node: Element | null = el; node; node = node.parentElement) {
    if ((node as HTMLElement).style?.display === 'none') return false
  }
  return true
}

function input(label: string): HTMLInputElement {
  const found = [...document.body.querySelectorAll<HTMLInputElement>(`input[aria-label="${label}"]`)].filter(shown)
  if (!found.length) throw new Error(`no input ${label}`)
  return found[found.length - 1]!
}

/** Submits the form around the input labelled label. */
async function submitWith(label: string): Promise<void> {
  input(label).closest('form')!.dispatchEvent(new Event('submit'))
  await flushPromises()
}

const REAUTH = '確認身分的管理員密碼'

/** The 確認身分 step: POST /api/reauth with password. */
async function confirmIdentity(password = 'admin pw'): Promise<void> {
  await fill(REAUTH, password)
  await submitWith(REAUTH)
}

const reauthApi = {
  'POST /api/reauth': (r: { body: unknown }) =>
    (r.body as { password: string }).password === 'admin pw'
      ? { status: 200, body: { reauth_expires_at: PASSED } }
      : { status: 403, body: { error: 'wrong password' } },
}
const expired = { status: 403, body: { error: 'confirm your password first', reauth_required: true } }

async function fill(label: string, value: string): Promise<void> {
  const el = input(label)
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

function button(text: string): HTMLButtonElement {
  const found = [...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === text && shown(b))
  if (!found.length) throw new Error(`no button ${text}`)
  return found[found.length - 1] as HTMLButtonElement
}

async function click(text: string): Promise<void> {
  button(text).click()
  await flushPromises()
}

async function submit(): Promise<void> {
  document.body.querySelector('form')!.dispatchEvent(new Event('submit'))
  await flushPromises()
}

function mountLogin(overrides: Partial<InstanceType<typeof LoginView>['$props']> = {}) {
  const props = {
    notice: '',
    login: vi.fn(async () => ({ secondFactor: 'totp' as const, ticket: 'tkt' })),
    loginTotp: vi.fn(async () => {}),
    loginPasskey: vi.fn(async () => {}),
    ...overrides,
  }
  wrapper = mount(LoginView, { attachTo: document.body, props, global: { plugins: [ElementPlus] } })
  return props
}

describe('LoginView', () => {
  it('asks for the authenticator code after the password and sends it with the ticket', async () => {
    installFakeApi({})
    const props = mountLogin()
    await fill('管理員密碼', 'correct horse battery')
    await submit()
    expect(props.login).toHaveBeenCalledWith('correct horse battery')

    const code = input('驗證碼')
    expect(document.activeElement).toBe(code)
    expect(code.getAttribute('autocomplete')).toBe('one-time-code')
    expect(code.getAttribute('inputmode')).toBe('numeric')
    expect(document.body.textContent).toContain('sudo backupctl web 2fa reset')
    expect(button('驗證').disabled).toBe(true)

    await fill('驗證碼', '123456')
    await submit()
    expect(props.loginTotp).toHaveBeenCalledWith('tkt', '123456')
  })

  it('shows a wrong code, and goes back to the password when the sign-in expired', async () => {
    installFakeApi({})
    const loginTotp = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(401, 'wrong code'))
      .mockRejectedValueOnce(new ApiError(401, 'the sign-in has expired; enter the password again'))
    mountLogin({ loginTotp })
    await fill('管理員密碼', 'pw')
    await submit()
    await fill('驗證碼', '000000')
    await submit()
    expect(document.body.textContent).toContain('驗證碼錯誤')
    expect(input('驗證碼').value).toBe('')
    expect(document.activeElement).toBe(input('驗證碼'))

    await fill('驗證碼', '111111')
    await submit()
    expect(document.body.querySelector('input[aria-label="驗證碼"]')).toBeNull()
    expect(input('管理員密碼')).toBeTruthy()
    expect(document.body.textContent).toContain('請重新輸入密碼')
  })

  it('返回 goes back to the password step', async () => {
    installFakeApi({})
    mountLogin()
    await fill('管理員密碼', 'pw')
    await submit()
    await click('← 返回輸入密碼')
    expect(input('管理員密碼')).toBeTruthy()
  })

  it('offers the passkey only when the browser supports it and a passkey exists here', async () => {
    installFakeApi({ 'GET /api/login/methods': () => ({ status: 200, body: { passkey: true, password: true } }) })
    mountLogin()
    await flushPromises()
    expect(document.body.textContent).not.toContain('使用 Passkey 登入')
    wrapper!.unmount()

    vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {})
    vi.stubGlobal('navigator', { ...navigator, credentials: { create: vi.fn(), get: vi.fn() } })
    const props = mountLogin()
    await flushPromises()
    await click('使用 Passkey 登入')
    expect(props.loginPasskey).toHaveBeenCalledOnce()
  })
})

function status(overrides: Partial<MFAStatus> = {}): MFAStatus {
  return { password: true, totp: false, totp_enabled_at: null, passkeys: [], rp_id: 'localhost', passkey_problem: '', ...overrides }
}

describe('TwoFactorCard', () => {
  it('confirms the password first, then shows the QR code and the grouped secret, then enables with a code', async () => {
    const { requests } = installFakeApi({
      ...reauthApi,
      'POST /api/mfa/totp/setup': () => ({
        status: 200,
        body: { secret: 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP', uri: 'otpauth://totp/homelab-backup:server-a?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=homelab-backup' },
      }),
      'POST /api/mfa/totp/enable': (r) =>
        (r.body as { code: string }).code === '123456'
          ? { status: 200, body: { totp: true } }
          : { status: 422, body: { error: 'wrong code' } },
    })
    wrapper = mount(TwoFactorCard, { attachTo: document.body, props: { enabled: false, enabledAt: null }, global: { plugins: [ElementPlus] } })
    expect(wrapper.text()).toContain('未啟用')
    await click('啟用')
    expect(document.body.textContent).toContain('sudo backupctl web 2fa reset')
    expect(document.body.querySelector('input[aria-label="驗證器 App 的驗證碼"]')).toBeNull()

    await confirmIdentity('nope')
    expect(document.body.textContent).toContain('管理員密碼錯誤')
    expect(requests.some((r) => r.path === '/api/mfa/totp/setup')).toBe(false)

    await confirmIdentity()
    expect(requests.find((r) => r.path === '/api/mfa/totp/setup')?.body).toEqual({})
    // QRCode.toDataURL finishes outside the promise queue
    const img = await vi.waitFor(() => {
      const found = document.body.querySelector<HTMLImageElement>('img.mfa-qr')
      if (!found) throw new Error('no QR code yet')
      return found
    })
    expect(img.getAttribute('src')).toMatch(/^data:image\/png;base64,/)
    expect(document.body.textContent).toContain('JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP')

    await fill('驗證器 App 的驗證碼', '654321')
    await submitWith('驗證器 App 的驗證碼')
    expect(document.body.textContent).toContain('驗證碼錯誤')

    await fill('驗證器 App 的驗證碼', '123 456')
    await submitWith('驗證器 App 的驗證碼')
    expect(requests.at(-1)?.body).toEqual({ code: '123456' })
    expect(wrapper.emitted('changed')).toHaveLength(1)
    expect(document.body.querySelector('img.mfa-qr')).toBeNull()
  })

  it('turns off after confirming the password', async () => {
    const { requests } = installFakeApi({ ...reauthApi, 'POST /api/mfa/totp/disable': () => ({ status: 200, body: { totp: false } }) })
    wrapper = mount(TwoFactorCard, {
      attachTo: document.body,
      props: { enabled: true, enabledAt: '2026-12-01T10:00:00Z' },
      global: { plugins: [ElementPlus] },
    })
    expect(wrapper.text()).toContain('已啟用')
    expect(wrapper.text()).toContain('起啟用')
    await click('關閉')
    expect(() => button('確認關閉')).toThrow()
    await confirmIdentity()
    await click('確認關閉')
    expect(requests.at(-1)).toMatchObject({ path: '/api/mfa/totp/disable', body: {} })
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })
})

describe('PasskeysCard', () => {
  it('explains that an IP address cannot have passkeys', async () => {
    installFakeApi({})
    wrapper = mount(PasskeysCard, {
      attachTo: document.body,
      props: { status: status({ rp_id: '', passkey_problem: 'ip-address' }) },
      global: { plugins: [ElementPlus] },
    })
    expect(wrapper.text()).toContain('http://localhost')
    expect(() => button('新增 Passkey')).toThrow()
  })

  it('adds a passkey through navigator.credentials.create and removes one, each after confirming the password', async () => {
    const create = vi.fn(async () => ({
      rawId: new Uint8Array([1, 2, 3]).buffer,
      response: {
        clientDataJSON: new Uint8Array([7]).buffer,
        getAuthenticatorData: () => new Uint8Array([8]).buffer,
        getPublicKey: () => new Uint8Array([9]).buffer,
        getPublicKeyAlgorithm: () => -7,
      },
    }))
    vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {})
    vi.stubGlobal('navigator', { ...navigator, userAgent: '', credentials: { create, get: vi.fn() } })
    const { requests } = installFakeApi({
      ...reauthApi,
      'POST /api/mfa/passkeys/options': () => ({
        status: 200,
        body: {
          challenge: 'AAEC', rp: { id: 'localhost', name: 'homelab-backup' }, user: { id: 'BAU', name: 'admin', displayName: 'x' },
          pubKeyCredParams: [{ type: 'public-key', alg: -7 }], timeout: 120000, attestation: 'none', excludeCredentials: [],
          authenticatorSelection: { residentKey: 'required', userVerification: 'required' },
        },
      }),
      'POST /api/mfa/passkeys': () => ({ status: 200, body: { id: 'AQID', name: 'Passkey', rp_id: 'localhost' } }),
      'POST /api/mfa/passkeys/old-key/remove': () => ({ status: 204 }),
    })
    wrapper = mount(PasskeysCard, {
      attachTo: document.body,
      props: {
        status: status({ passkeys: [{ id: 'old-key', name: 'Old phone', rp_id: 'localhost', created: '2026-11-01T00:00:00Z', last_used: null }] }),
      },
      global: { plugins: [ElementPlus] },
    })
    expect(wrapper.text()).toContain('Old phone')
    expect(wrapper.text()).toContain('尚未使用')
    expect(document.body.textContent).not.toContain('不支援')
    await click('新增 Passkey')
    expect(document.body.querySelector('input[aria-label="Passkey 名稱"]')).toBeNull()
    await confirmIdentity()
    expect(input('Passkey 名稱').value).toBe('Passkey')

    await submitWith('Passkey 名稱')
    expect(create).toHaveBeenCalledOnce()
    expect(requests.find((r) => r.path === '/api/mfa/passkeys/options')?.body).toEqual({})
    expect(requests.find((r) => r.path === '/api/mfa/passkeys')?.body).toEqual({
      challenge: 'AAEC', name: 'Passkey', id: 'AQID', client_data_json: base64urlEncode(new Uint8Array([7])),
      authenticator_data: 'CA', public_key: 'CQ', public_key_algorithm: -7,
    })
    expect(wrapper.emitted('changed')).toHaveLength(1)

    await click('移除')
    await confirmIdentity()
    await click('確認移除')
    expect(requests.at(-1)).toMatchObject({ path: '/api/mfa/passkeys/old-key/remove', body: {} })
    expect(wrapper.emitted('changed')).toHaveLength(2)
  })

  it('goes back to the password step when the confirmation has expired', async () => {
    installFakeApi({ ...reauthApi, 'POST /api/mfa/passkeys/old-key/remove': () => expired })
    wrapper = mount(PasskeysCard, {
      attachTo: document.body,
      props: {
        status: status({ passkeys: [{ id: 'old-key', name: 'Old phone', rp_id: 'localhost', created: '2026-11-01T00:00:00Z', last_used: null }] }),
      },
      global: { plugins: [ElementPlus] },
    })
    await click('移除')
    await confirmIdentity()
    await click('確認移除')
    expect(document.body.textContent).toContain('確認已逾時，請重新確認身分')
    expect(input(REAUTH)).toBeTruthy()
    expect(() => button('確認移除')).toThrow()
    expect(wrapper.emitted('changed')).toBeUndefined()
  })
})
