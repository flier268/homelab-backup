// Sign-in factors besides the password: the authenticator app (TOTP) and
// passkeys. Requests and the messages for their failures.

import { ApiError, apiRequest } from '../api/client'
import type {
  MFAStatus,
  PasskeyAdded,
  PasskeyCreationOptionsJSON,
  PasskeyProblem,
  PasskeyRequestOptionsJSON,
  TOTPSetup,
} from '../api/types'
import { createPasskey, getPasskey, PasskeyError, passkeysSupported } from './webauthn'

export function loadMFA(): Promise<MFAStatus> {
  return apiRequest<MFAStatus>('/api/mfa')
}

/** The message when the confirmation window (POST /api/reauth) has passed. */
export const REAUTH_EXPIRED = '確認已逾時，請重新確認身分'

/** How to recover when no passkey works and no password is set. */
export const SET_PASSWORD_HINT = '在主機上執行 sudo backupctl web passwd 重新設定管理員密碼'

/**
 * The session's confirmation window (five minutes after POST /api/reauth or
 * /api/reauth/passkey), on the browser's clock: the server's end time less
 * the skew the session store measured from SessionInfo.now. The gates skip
 * the confirmation while it lives; the server still decides (403
 * reauth_required sends them back to it).
 */
let reauthEnd = 0
let clockSkew = 0
/** Not trusted in the last seconds: the request could arrive after the end. */
const REAUTH_MARGIN_MS = 5_000

/**
 * Takes the window from the server: reauth_expires_at of SessionInfo or of
 * a confirmation ("" or absent: none). skew is server minus browser clock,
 * when known.
 */
export function trackReauth(expiresAt: string | undefined, skew?: number): void {
  if (skew !== undefined) clockSkew = skew
  const end = expiresAt ? Date.parse(expiresAt) : NaN
  reauthEnd = Number.isNaN(end) ? 0 : end - clockSkew
}

/** The confirmation window lives (at now, the browser's clock). */
export function reauthLive(now = Date.now()): boolean {
  return now < reauthEnd - REAUTH_MARGIN_MS
}

/** Forgets the window (the server said it has passed; signed out; tests). */
export function forgetReauth(): void {
  reauthEnd = 0
}

/**
 * Confirms the administrator password for this session's account changes
 * (password, sign-in factors) and destructive tasks of the next five minutes.
 */
export async function reauth(password: string): Promise<{ reauth_expires_at: string }> {
  const answer = await apiRequest<{ reauth_expires_at: string }>('/api/reauth', { method: 'POST', body: { password } })
  trackReauth(answer.reauth_expires_at)
  return answer
}

/** Like reauth, with a passkey of this host name instead of the password. */
export async function reauthPasskey(
  get: (options: PasskeyRequestOptionsJSON) => ReturnType<typeof getPasskey> = getPasskey,
): Promise<{ reauth_expires_at: string }> {
  const options = await apiRequest<PasskeyRequestOptionsJSON>('/api/reauth/passkey/options', { method: 'POST' })
  const body = await get(options)
  const answer = await apiRequest<{ reauth_expires_at: string }>('/api/reauth/passkey', { method: 'POST', body })
  trackReauth(answer.reauth_expires_at)
  return answer
}

/** The account change was refused because the confirmation has expired. */
export function reauthRequired(error: unknown): boolean {
  return error instanceof ApiError && error.status === 403 && error.details.reauth_required === true
}

/** The server has no administrator password (passkeys only). */
export function noPassword(error: unknown): boolean {
  return error instanceof ApiError && error.details.no_password === true
}

/** How this session can confirm its identity (ReauthStep). */
export interface ConfirmMethods {
  password: boolean
  /** A passkey of this host name can be used in this browser. */
  passkey: boolean
  /** Why no passkey can be used here, when passkeys exist ("" otherwise). */
  passkeyNote: string
}

/** What ReauthStep offers for status (GET /api/mfa). */
export function confirmMethods(status: MFAStatus, supported = passkeysSupported(), port = ''): ConfirmMethods {
  const here = status.passkey_problem === '' && status.passkeys.some((p) => p.rp_id === status.rp_id)
  const passkey = here && supported
  let passkeyNote = ''
  if (!passkey && status.passkeys.length) {
    const hosts = [...new Set(status.passkeys.map((p) => p.rp_id))].join('、')
    if (status.passkey_problem) passkeyNote = passkeyProblemText(status.passkey_problem, port)
    else if (!here) passkeyNote = `這個主機名稱（${status.rp_id}）沒有註冊的 passkey；passkey 註冊於 ${hosts}`
    else passkeyNote = '這個瀏覽器不支援 passkey'
    if (!status.password) passkeyNote += `。請改從 ${hosts} 開啟網頁並登入後再確認，或${SET_PASSWORD_HINT}`
  }
  return { password: status.password, passkey, passkeyNote }
}

/** The message for a failed passkey confirmation, or "" when the user cancelled or the session ended (401). */
export function passkeyReauthFailure(error: unknown, port = ''): string {
  if (error instanceof PasskeyError) return error.cancelled ? '' : error.message
  if (error instanceof ApiError) {
    switch (error.status) {
      case 401:
        // The session ended; the client already shows the sign-in page.
        return ''
      case 403:
        return 'Passkey 確認失敗：這個 passkey 未在此註冊，或驗證被拒絕'
      case 409: {
        const problem = error.details.passkey_problem
        if (problem === 'ip-address' || problem === 'insecure') return passkeyProblemText(problem, port)
        if (error.message.includes('expired')) return 'Passkey 驗證已逾時，請再試一次'
        return '這個主機名稱沒有註冊的 passkey'
      }
      case 429:
        return `錯誤次數過多，請 ${error.retryAfter ?? 30} 秒後再試`
    }
  }
  return error instanceof Error ? error.message : String(error)
}

export function setupTOTP(): Promise<TOTPSetup> {
  return apiRequest<TOTPSetup>('/api/mfa/totp/setup', { method: 'POST', body: {} })
}

export async function enableTOTP(code: string): Promise<void> {
  await apiRequest('/api/mfa/totp/enable', { method: 'POST', body: { code: normalizeCode(code) } })
}

export async function disableTOTP(): Promise<void> {
  await apiRequest('/api/mfa/totp/disable', { method: 'POST', body: {} })
}

/** Asks for the options, creates the passkey in the browser, and registers it. */
export async function addPasskey(
  name: string,
  create: (options: PasskeyCreationOptionsJSON) => ReturnType<typeof createPasskey> = createPasskey,
): Promise<PasskeyAdded> {
  const options = await apiRequest<PasskeyCreationOptionsJSON>('/api/mfa/passkeys/options', { method: 'POST', body: {} })
  const body = await create(options)
  return apiRequest<PasskeyAdded>('/api/mfa/passkeys', { method: 'POST', body: { ...body, name: name.trim() } })
}

export async function removePasskey(id: string): Promise<void> {
  await apiRequest(`/api/mfa/passkeys/${encodeURIComponent(id)}/remove`, { method: 'POST', body: {} })
}

/** The code as the server wants it: digits only. */
export function normalizeCode(code: string): string {
  return code.replace(/\D/g, '')
}

/** The secret in groups of four, for typing into the app by hand. */
export function groupSecret(secret: string): string {
  return secret.replace(/\s+/g, '').replace(/(.{4})(?=.)/g, '$1 ')
}

/** Why passkeys cannot be added at this address. */
export function passkeyProblemText(problem: PasskeyProblem, port: string): string {
  if (problem === 'ip-address') {
    const local = `http://localhost${port ? `:${port}` : ''}`
    return `Passkey 需要用主機名稱開啟網頁，請改用 ${local}（例如經 SSH tunnel）或網域名稱`
  }
  if (problem === 'insecure') return 'Passkey 需要 HTTPS（或 localhost）'
  return ''
}

/**
 * The message for a failed signed-in MFA request, or "" for a 401 (the
 * browser is being signed out; the sign-in page says why).
 */
export function mfaErrorText(error: unknown): string {
  if (error instanceof PasskeyError) return error.message
  if (!(error instanceof ApiError)) return error instanceof Error ? error.message : String(error)
  switch (error.status) {
    case 401:
      return ''
    case 403:
      return reauthRequired(error) ? REAUTH_EXPIRED : '管理員密碼錯誤'
    case 429:
      return `錯誤次數過多，請 ${error.retryAfter ?? 30} 秒後再試`
    case 409:
      if (noPassword(error)) return '目前沒有設定管理員密碼，請改用 passkey 確認'
      return `無法完成：${error.message}（請重新開始）`
    case 422:
      return `伺服器拒絕：${error.message}`
    default:
      return error.message
  }
}

export interface TOTPLoginFailure {
  message: string
  /** The ticket is gone: enter the password again. */
  backToPassword: boolean
}

/** The message for a failed POST /api/login/totp. */
export function totpLoginFailure(error: unknown): TOTPLoginFailure {
  if (error instanceof ApiError) {
    if (error.status === 401 && error.message === 'wrong code') {
      return { message: '驗證碼錯誤，請確認手機與伺服器的時間正確', backToPassword: false }
    }
    if (error.status === 401) return { message: '登入步驟已逾時，請重新輸入密碼', backToPassword: true }
    if (error.status === 429) {
      return { message: `錯誤次數過多，請 ${error.retryAfter ?? 30} 秒後再試`, backToPassword: false }
    }
  }
  return { message: error instanceof Error ? error.message : String(error), backToPassword: false }
}

/** The message for a failed passkey sign-in, or "" when the user cancelled. */
export function passkeyLoginFailure(error: unknown, passwordSet = true): string {
  if (error instanceof PasskeyError) return error.cancelled ? '' : error.message
  if (error instanceof ApiError) {
    if (error.status === 401) return 'Passkey 登入失敗：這個 passkey 未在此註冊，或驗證已逾時'
    if (error.status === 409) return passwordSet ? '這個網址不能使用 passkey，請以密碼登入' : '這個網址不能使用 passkey'
    if (error.status === 429) return `錯誤次數過多，請 ${error.retryAfter ?? 30} 秒後再試`
  }
  return error instanceof Error ? error.message : String(error)
}
