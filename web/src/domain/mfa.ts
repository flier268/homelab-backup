// Sign-in factors besides the password: the authenticator app (TOTP) and
// passkeys. Requests and the messages for their failures.

import { ApiError, apiRequest } from '../api/client'
import type {
  MFAStatus,
  PasskeyAdded,
  PasskeyCreationOptionsJSON,
  PasskeyProblem,
  TOTPSetup,
} from '../api/types'
import { createPasskey, PasskeyError } from './webauthn'

export function loadMFA(): Promise<MFAStatus> {
  return apiRequest<MFAStatus>('/api/mfa')
}

/** The message when the confirmation window (POST /api/reauth) has passed. */
export const REAUTH_EXPIRED = '確認已逾時，請重新輸入密碼'

/**
 * Confirms the administrator password for this session's account changes
 * (password, sign-in factors) of the next five minutes.
 */
export function reauth(password: string): Promise<{ reauth_expires_at: string }> {
  return apiRequest('/api/reauth', { method: 'POST', body: { password } })
}

/** The account change was refused because the confirmation has expired. */
export function reauthRequired(error: unknown): boolean {
  return error instanceof ApiError && error.status === 403 && error.details.reauth_required === true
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
export function passkeyLoginFailure(error: unknown): string {
  if (error instanceof PasskeyError) return error.cancelled ? '' : error.message
  if (error instanceof ApiError) {
    if (error.status === 401) return 'Passkey 登入失敗：這個 passkey 未在此註冊，或驗證已逾時'
    if (error.status === 409) return '這個網址不能使用 passkey，請以密碼登入'
    if (error.status === 429) return `錯誤次數過多，請 ${error.retryAfter ?? 30} 秒後再試`
  }
  return error instanceof Error ? error.message : String(error)
}
