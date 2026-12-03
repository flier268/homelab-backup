// The signed-in session: sign-in and sign-out, the CSRF token, and the
// automatic sign-out. The server ends a session after idle_timeout without
// user activity and after session_max_age in any case. Background polling
// (X-HB-Poll) never counts as activity, so this store watches the user
// (pointer, keys, wheel) and, at most every 30 seconds, tells the server
// with POST /api/session/refresh. A minute before either limit it raises a
// warning; at the limit it signs out.

import { reactive, readonly } from 'vue'
import { ApiError, apiRequest, configureClient, type RequestOptions } from '../api/client'
import type { SessionInfo } from '../api/types'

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
}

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
    state.info = info
    state.status = 'signed-in'
    state.notice = ''
    state.warning = null
  }

  function signOut(notice: string): void {
    stopWatching()
    state.status = 'signed-out'
    state.info = null
    state.warning = null
    state.notice = notice
  }

  function tick(): void {
    const info = state.info
    if (state.status !== 'signed-in' || !info) return
    const now = deps.now()
    const idleLeft = Date.parse(info.idle_expires_at) - now
    const absoluteLeft = Date.parse(info.absolute_expires_at) - now
    if (Math.min(idleLeft, absoluteLeft) <= 0) {
      signOut(EXPIRED_NOTICE)
      return
    }
    if (active && now - lastRefresh >= REFRESH_INTERVAL_MS && !refreshing) {
      void refresh()
    }
    const warningMs = WARNING_SECONDS * 1000
    if (absoluteLeft <= warningMs && absoluteLeft <= idleLeft) {
      state.warning = { reason: 'absolute', seconds: Math.ceil(absoluteLeft / 1000) }
    } else if (idleLeft <= warningMs) {
      state.warning = { reason: 'idle', seconds: Math.ceil(idleLeft / 1000) }
    } else {
      state.warning = null
    }
  }

  /** Extends the idle timeout (user activity or 繼續使用). */
  async function refresh(): Promise<void> {
    refreshing = true
    active = false
    lastRefresh = deps.now()
    try {
      const info = await deps.request<SessionInfo>('/api/session/refresh', { method: 'POST' })
      if (state.status === 'signed-in') {
        state.info = info
        state.warning = null
      }
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) signOut(EXPIRED_NOTICE)
    } finally {
      refreshing = false
    }
  }

  async function login(password: string): Promise<void> {
    const info = await deps.request<SessionInfo>('/api/login', {
      method: 'POST',
      body: { password },
      allowUnauthorized: true,
    })
    signedIn(info)
    startWatching()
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
   * Changes the administrator password. The server ends every session and
   * returns a new one for this browser (the cookie is replaced).
   */
  async function changePassword(current: string, next: string): Promise<void> {
    const info = await deps.request<SessionInfo>('/api/password', {
      method: 'POST',
      body: { current, new: next },
    })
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
    logout,
    restore,
    refresh,
    changePassword,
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
}
