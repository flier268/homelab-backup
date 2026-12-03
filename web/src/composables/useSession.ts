// The signed-in session: sign-in and sign-out, the CSRF token, and the
// automatic sign-out. The server decides: the HttpOnly session cookie ends
// after idle_timeout without user activity and after session_max_age in any
// case, and every request checks it. Background polling (X-HB-Poll) never
// counts as activity, so this store watches the user (pointer, keys, wheel)
// and, at most every 30 seconds, tells the server with POST
// /api/session/refresh. The countdown only drives the warning: it runs on
// the server's clock (the "now" of each answer), and when the warning
// starts or the limit passes it asks the server (GET /api/session, as a
// poll so it extends nothing). Signed out only when the server says so (or
// cannot be reached past the limit); another tab may have kept it alive.

import { reactive, readonly } from 'vue'
import { ApiError, apiRequest, configureClient, type RequestOptions } from '../api/client'
import type { PasskeyLoginBody, PasskeyRequestOptionsJSON, SecondFactorAnswer, SessionInfo } from '../api/types'
import { forgetReauth, trackReauth } from '../domain/mfa'
import { getPasskey } from '../domain/webauthn'

export type SessionStatus = 'unknown' | 'signed-in' | 'signed-out'

export interface SessionWarning {
  reason: 'idle' | 'absolute'
  seconds: number
}

export interface SessionState {
  status: SessionStatus
  info: SessionInfo | null
  /** Shown on the sign-in page (why the user was signed out). */
  notice: string
  warning: SessionWarning | null
}

export interface SessionDeps {
  request: <T>(path: string, options?: RequestOptions) => Promise<T>
  now: () => number
  setInterval: (fn: () => void, ms: number) => unknown
  clearInterval: (handle: unknown) => void
  events: Pick<EventTarget, 'addEventListener' | 'removeEventListener'>
  /** Signs with a passkey in the browser (navigator.credentials.get). */
  passkey?: (options: PasskeyRequestOptionsJSON) => Promise<PasskeyLoginBody>
}

/** What a correct password leads to: signed in, or the authenticator app's code next. */
export type LoginResult = { secondFactor: null } | { secondFactor: 'totp'; ticket: string }

export const EXPIRED_NOTICE = '登入已逾時，請重新登入'
export const WARNING_SECONDS = 60
export const REFRESH_INTERVAL_MS = 30_000
const ACTIVITY_EVENTS = ['pointerdown', 'keydown', 'wheel'] as const

export function createSession(deps: SessionDeps) {
  const state = reactive<SessionState>({ status: 'unknown', info: null, notice: '', warning: null })
  let ticker: unknown = null
  let active = false
  let lastRefresh = 0
  let refreshing = false
  /** Server clock minus browser clock, from the last answer. */
  let skew = 0
  /** The deadline already checked with the server in the warning window. */
  let checkedDeadline = ''
  let checking = false

  const onActivity = (): void => {
    active = true
  }

  function stopWatching(): void {
    if (ticker !== null) deps.clearInterval(ticker)
    ticker = null
    for (const name of ACTIVITY_EVENTS) deps.events.removeEventListener(name, onActivity)
  }

  function startWatching(): void {
    stopWatching()
    active = false
    lastRefresh = deps.now()
    for (const name of ACTIVITY_EVENTS) deps.events.addEventListener(name, onActivity)
    ticker = deps.setInterval(tick, 1000)
  }

  function signedIn(info: SessionInfo): void {
    accept(info)
    state.status = 'signed-in'
    state.notice = ''
  }

  function accept(info: SessionInfo): void {
    if (info.now) {
      const server = Date.parse(info.now)
      if (!Number.isNaN(server)) skew = server - deps.now()
    }
    trackReauth(info.reauth_expires_at, skew)
    state.info = info
    showWarning()
  }

  /** Time left before the idle and absolute limits, on the server clock. */
  function left(info: SessionInfo): { idle: number; absolute: number } {
    const now = deps.now() + skew
    return { idle: Date.parse(info.idle_expires_at) - now, absolute: Date.parse(info.absolute_expires_at) - now }
  }

  /** The warning window: a minute, or half the idle timeout when shorter. */
  function warningWindow(info: SessionInfo): number {
    const idleSeconds = info.idle_timeout_seconds > 0 ? info.idle_timeout_seconds : Infinity
    return Math.min(WARNING_SECONDS, idleSeconds / 2) * 1000
  }

  function showWarning(): void {
    const info = state.info
    if (!info) return
    const { idle, absolute } = left(info)
    const warningMs = warningWindow(info)
    if (absolute <= warningMs && absolute <= idle) {
      state.warning = { reason: 'absolute', seconds: Math.max(0, Math.ceil(absolute / 1000)) }
    } else if (idle <= warningMs) {
      state.warning = { reason: 'idle', seconds: Math.max(0, Math.ceil(idle / 1000)) }
    } else {
      state.warning = null
    }
  }

  function signOut(notice: string): void {
    stopWatching()
    forgetReauth()
    state.status = 'signed-out'
    state.info = null
    state.warning = null
    state.notice = notice
  }

  /** Asks the server whether the session lives (extends nothing). */
  async function check(expired: boolean): Promise<void> {
    checking = true
    try {
      const info = await deps.request<SessionInfo>('/api/session', { poll: true, allowUnauthorized: true })
      if (state.status === 'signed-in') accept(info)
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) signOut(EXPIRED_NOTICE)
      else if (expired) signOut(EXPIRED_NOTICE)
    } finally {
      checking = false
    }
  }

  function tick(): void {
    const info = state.info
    if (state.status !== 'signed-in' || !info) return
    const { idle, absolute } = left(info)
    showWarning()
    if (Math.min(idle, absolute) <= 0) {
      if (!checking) void check(true)
      return
    }
    if (active && deps.now() - lastRefresh >= REFRESH_INTERVAL_MS && !refreshing) {
      void refresh()
    }
    const deadline = idle <= absolute ? info.idle_expires_at : info.absolute_expires_at
    if (Math.min(idle, absolute) <= warningWindow(info) && checkedDeadline !== deadline && !checking) {
      checkedDeadline = deadline
      void check(false)
    }
  }

  /** Extends the idle timeout (user activity or 繼續使用). */
  async function refresh(): Promise<void> {
    refreshing = true
    active = false
    lastRefresh = deps.now()
    try {
      const info = await deps.request<SessionInfo>('/api/session/refresh', { method: 'POST' })
      if (state.status === 'signed-in') accept(info)
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) signOut(EXPIRED_NOTICE)
    } finally {
      refreshing = false
    }
  }

  function started(info: SessionInfo): void {
    signedIn(info)
    startWatching()
  }

  /**
   * Signs in with the password. With the authenticator app on, the server
   * answers with a ticket for loginTOTP instead, and this stays signed out.
   */
  async function login(password: string): Promise<LoginResult> {
    const answer = await deps.request<SessionInfo | SecondFactorAnswer>('/api/login', {
      method: 'POST',
      body: { password },
      allowUnauthorized: true,
    })
    if ('second_factor' in answer) {
      if (answer.second_factor !== 'totp') throw new Error(`unsupported sign-in step: ${String(answer.second_factor)}`)
      return { secondFactor: 'totp', ticket: answer.ticket }
    }
    started(answer)
    return { secondFactor: null }
  }

  /** The second step: the ticket from login and a code from the authenticator app. */
  async function loginTOTP(ticket: string, code: string): Promise<void> {
    const info = await deps.request<SessionInfo>('/api/login/totp', {
      method: 'POST',
      body: { ticket, code: code.replace(/\D/g, '') },
      allowUnauthorized: true,
    })
    started(info)
  }

  /** Signs in with a passkey (no password). */
  async function loginPasskey(): Promise<void> {
    const options = await deps.request<PasskeyRequestOptionsJSON>('/api/login/passkey/options', {
      method: 'POST',
      allowUnauthorized: true,
    })
    const body = await (deps.passkey ?? getPasskey)(options)
    const info = await deps.request<SessionInfo>('/api/login/passkey', {
      method: 'POST',
      body,
      allowUnauthorized: true,
    })
    started(info)
  }

  async function logout(): Promise<void> {
    try {
      await deps.request('/api/logout', { method: 'POST', allowUnauthorized: true })
    } catch {
      // signed out locally either way
    }
    signOut('已登出')
  }

  /** Picks up an existing session on page load. */
  async function restore(): Promise<void> {
    try {
      const info = await deps.request<SessionInfo>('/api/session', { allowUnauthorized: true })
      signedIn(info)
      startWatching()
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) {
        signOut('')
      } else {
        signOut(error instanceof Error ? error.message : String(error))
      }
    }
  }

  /**
   * Changes the administrator password (or sets one when there is none),
   * after a confirmation (POST /api/reauth or /api/reauth/passkey). The server ends every session and returns a new one
   * for this browser (the cookie is replaced).
   */
  async function changePassword(next: string): Promise<void> {
    const info = await deps.request<SessionInfo>('/api/password', {
      method: 'POST',
      body: { new: next },
    })
    signedIn(info)
    startWatching()
  }

  /**
   * Removes the administrator password (passkeys only from now on; the
   * authenticator app is turned off too), after a confirmation. Like
   * changePassword, every session ends and this browser gets a new one.
   */
  async function removePassword(): Promise<void> {
    const info = await deps.request<SessionInfo>('/api/password/remove', { method: 'POST' })
    signedIn(info)
    startWatching()
  }

  /** Called by the API client when any request gets 401. */
  function unauthorized(): void {
    if (state.status === 'signed-in') signOut(EXPIRED_NOTICE)
  }

  return {
    state: readonly(state) as Readonly<SessionState>,
    login,
    loginTOTP,
    loginPasskey,
    logout,
    restore,
    refresh,
    changePassword,
    removePassword,
    unauthorized,
    tick,
    dispose: stopWatching,
    csrf: () => state.info?.csrf ?? null,
  }
}

export type Session = ReturnType<typeof createSession>

let shared: Session | null = null

/** The application's session, wired to the API client. */
export function useSession(): Session {
  if (!shared) {
    shared = createSession({
      request: apiRequest,
      now: () => Date.now(),
      setInterval: (fn, ms) => window.setInterval(fn, ms),
      clearInterval: (handle) => window.clearInterval(handle as number),
      events: window,
    })
    const session = shared
    configureClient({ csrf: session.csrf, onUnauthorized: session.unauthorized })
  }
  return shared
}

/** Forgets the shared session (tests). */
export function resetSessionForTests(): void {
  shared?.dispose()
  shared = null
  forgetReauth()
}
