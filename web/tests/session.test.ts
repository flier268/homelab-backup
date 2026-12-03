import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../src/api/client'
import type { SessionInfo } from '../src/api/types'
import { createSession, EXPIRED_NOTICE, type SessionDeps } from '../src/composables/useSession'

const T0 = Date.parse('2026-12-03T12:00:00Z')
const MIN = 60_000

function info(lastActive: number, serverNow: number, idleMs = 15 * MIN, absoluteMs = 12 * 60 * MIN): SessionInfo {
  return {
    csrf: 'tok',
    idle_expires_at: new Date(lastActive + idleMs).toISOString(),
    absolute_expires_at: new Date(T0 + absoluteMs).toISOString(),
    idle_timeout_seconds: idleMs / 1000,
    version: '1.3.0',
    now: new Date(serverNow).toISOString(),
  }
}

/**
 * A fake server that, like the real one, keeps the session's last activity
 * and answers 401 once it is past the idle or absolute limit. skewMs is how
 * far the browser's clock is ahead of the server's.
 */
function harness(absoluteMs = 12 * 60 * MIN, skewMs = 0) {
  let now = T0
  let lastActive = T0
  let reachable = true
  let tickFn: (() => void) | null = null
  const events = new EventTarget()
  const calls: string[] = []
  const request = vi.fn(async (path: string, options?: { poll?: boolean }) => {
    calls.push(options?.poll ? `${path} (poll)` : path)
    if (!reachable) throw new TypeError('Failed to fetch')
    if (path === '/api/logout') return undefined
    if (path === '/api/login') lastActive = now
    else if (now >= lastActive + 15 * MIN || now >= T0 + absoluteMs) throw new ApiError(401, 'sign in first')
    else if (!options?.poll) lastActive = now
    return info(lastActive, now, 15 * MIN, absoluteMs)
  }) as unknown as SessionDeps['request']
  const deps: SessionDeps = {
    request,
    now: () => now + skewMs,
    setInterval: (fn) => {
      tickFn = fn
      return 1
    },
    clearInterval: () => {
      tickFn = null
    },
    events,
  }
  const session = createSession(deps)
  return {
    session,
    calls,
    events,
    /** Activity in another tab (extends the session on the server). */
    otherTab() {
      lastActive = now
    },
    set reachable(value: boolean) {
      reachable = value
    },
    get ticking() {
      return tickFn !== null
    },
    /** Advances the clock in one-second ticks. */
    async advance(ms: number) {
      for (let elapsed = 0; elapsed < ms; elapsed += 1000) {
        now += 1000
        tickFn?.()
        await Promise.resolve()
      }
    },
  }
}

describe('session', () => {
  it('extends the idle timeout only after user activity, at most every 30 seconds', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    expect(h.session.state.status).toBe('signed-in')
    expect(h.session.csrf()).toBe('tok')

    await h.advance(5 * MIN)
    expect(h.calls.filter((c) => c === '/api/session/refresh')).toHaveLength(0)

    h.events.dispatchEvent(new Event('keydown'))
    await h.advance(1000)
    expect(h.calls.filter((c) => c === '/api/session/refresh')).toHaveLength(1)

    h.events.dispatchEvent(new Event('pointerdown'))
    await h.advance(10_000)
    expect(h.calls.filter((c) => c === '/api/session/refresh')).toHaveLength(1)
    await h.advance(20_000)
    expect(h.calls.filter((c) => c === '/api/session/refresh')).toHaveLength(2)
  })

  it('warns a minute before the idle timeout and signs out when the server says it ended', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    await h.advance(14 * MIN - 1000)
    expect(h.session.state.warning).toBeNull()
    await h.advance(1000)
    expect(h.session.state.warning).toEqual({ reason: 'idle', seconds: 60 })
    // The warning asks the server once, without extending the session.
    expect(h.calls.filter((c) => c === '/api/session (poll)')).toHaveLength(1)

    await h.advance(60_000)
    expect(h.session.state.status).toBe('signed-out')
    expect(h.session.state.notice).toBe(EXPIRED_NOTICE)
    expect(h.ticking).toBe(false)
    expect(h.calls).not.toContain('/api/session/refresh')
  })

  it('warns for half the idle timeout when that is under a minute', async () => {
    const session = createSession({
      request: (async () => info(T0, T0, MIN)) as SessionDeps['request'],
      now: () => T0 + 20_000,
      setInterval: () => 1,
      clearInterval: () => {},
      events: new EventTarget(),
    })
    await session.login('correct horse battery')
    session.tick()
    expect(session.state.warning).toBeNull()
  })

  it('stays signed in when another tab kept the session alive', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    await h.advance(10 * MIN)
    h.otherTab()
    await h.advance(5 * MIN)
    expect(h.session.state.status).toBe('signed-in')
    expect(h.session.state.warning).toBeNull()
    await h.advance(10 * MIN)
    expect(h.session.state.status).toBe('signed-out')
  })

  it('counts down on the server clock, not the browser clock', async () => {
    // The browser clock is 10 minutes ahead: on its own it would warn at once.
    const h = harness(undefined, 10 * MIN)
    await h.session.login('correct horse battery')
    await h.advance(13 * MIN)
    expect(h.session.state.warning).toBeNull()
    expect(h.session.state.status).toBe('signed-in')
    await h.advance(2 * MIN + 1000)
    expect(h.session.state.status).toBe('signed-out')
  })

  it('signs out past the limit when the server cannot be reached', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    h.reachable = false
    await h.advance(14 * MIN + 30_000)
    expect(h.session.state.status).toBe('signed-in')
    await h.advance(31_000)
    expect(h.session.state.status).toBe('signed-out')
  })

  it('繼續使用 refreshes the session and clears the warning', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    await h.advance(14 * MIN + 30_000)
    expect(h.session.state.warning?.reason).toBe('idle')
    await h.session.refresh()
    expect(h.session.state.warning).toBeNull()
    await h.advance(10 * MIN)
    expect(h.session.state.status).toBe('signed-in')
  })

  it('cannot extend past the absolute lifetime', async () => {
    const h = harness(20 * MIN)
    await h.session.login('correct horse battery')
    for (let i = 0; i < 19; i++) {
      h.events.dispatchEvent(new Event('wheel'))
      await h.advance(MIN)
    }
    expect(h.session.state.warning?.reason).toBe('absolute')
    await h.advance(MIN)
    expect(h.session.state.status).toBe('signed-out')
    expect(h.session.state.notice).toBe(EXPIRED_NOTICE)
  })

  it('a 401 from any request signs out', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    h.session.unauthorized()
    expect(h.session.state.status).toBe('signed-out')
    expect(h.session.state.notice).toBe(EXPIRED_NOTICE)
  })

  it('restore without a session goes to the sign-in page without a notice', async () => {
    const session = createSession({
      request: (async () => {
        throw new ApiError(401, 'sign in first')
      }) as SessionDeps['request'],
      now: () => T0,
      setInterval: () => 1,
      clearInterval: () => {},
      events: new EventTarget(),
    })
    await session.restore()
    expect(session.state.status).toBe('signed-out')
    expect(session.state.notice).toBe('')
  })

  it('logout tells the server and stops the timers', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    await h.session.logout()
    expect(h.calls).toContain('/api/logout')
    expect(h.session.state.status).toBe('signed-out')
    expect(h.ticking).toBe(false)
  })
})

describe('session sign-in factors', () => {
  function deps(answers: Record<string, () => unknown>, passkey?: SessionDeps['passkey']) {
    const calls: { path: string; body: unknown }[] = []
    const request = vi.fn(async (path: string, options?: { body?: unknown }) => {
      calls.push({ path, body: options?.body })
      const answer = answers[path]
      if (!answer) throw new ApiError(404, 'no such API endpoint')
      return answer()
    }) as unknown as SessionDeps['request']
    let ticking = false
    const d: SessionDeps = {
      request,
      now: () => T0,
      setInterval: () => {
        ticking = true
        return 1
      },
      clearInterval: () => {
        ticking = false
      },
      events: new EventTarget(),
      passkey,
    }
    return { session: createSession(d), calls, ticking: () => ticking }
  }

  it('a password with the authenticator app on returns a ticket and stays signed out', async () => {
    const h = deps({
      '/api/login': () => ({ second_factor: 'totp', ticket: 'tkt' }),
      '/api/login/totp': () => info(T0, T0),
    })
    expect(await h.session.login('correct horse battery')).toEqual({ secondFactor: 'totp', ticket: 'tkt' })
    expect(h.session.state.status).not.toBe('signed-in')
    expect(h.session.state.info).toBeNull()
    expect(h.ticking()).toBe(false)

    await h.session.loginTOTP('tkt', '123 456')
    expect(h.calls.at(-1)).toEqual({ path: '/api/login/totp', body: { ticket: 'tkt', code: '123456' } })
    expect(h.session.state.status).toBe('signed-in')
    expect(h.session.csrf()).toBe('tok')
    expect(h.ticking()).toBe(true)
  })

  it('a password without a second factor signs in as before', async () => {
    const h = deps({ '/api/login': () => info(T0, T0) })
    expect(await h.session.login('correct horse battery')).toEqual({ secondFactor: null })
    expect(h.session.state.status).toBe('signed-in')
  })

  it('a wrong code leaves the browser signed out', async () => {
    const h = deps({
      '/api/login/totp': () => {
        throw new ApiError(401, 'wrong code')
      },
    })
    await expect(h.session.loginTOTP('tkt', '000000')).rejects.toMatchObject({ status: 401 })
    expect(h.session.state.status).not.toBe('signed-in')
  })

  it('signs in with a passkey: options, the browser ceremony, then the assertion', async () => {
    const body = { challenge: 'chal', id: 'cred', client_data_json: 'c', authenticator_data: 'a', signature: 's' }
    const passkey = vi.fn(async () => body)
    const h = deps(
      {
        '/api/login/passkey/options': () => ({ challenge: 'chal', rpId: 'localhost', timeout: 120000, userVerification: 'required' }),
        '/api/login/passkey': () => info(T0, T0),
      },
      passkey,
    )
    await h.session.loginPasskey()
    expect(passkey).toHaveBeenCalledWith({ challenge: 'chal', rpId: 'localhost', timeout: 120000, userVerification: 'required' })
    expect(h.calls.map((c) => c.path)).toEqual(['/api/login/passkey/options', '/api/login/passkey'])
    expect(h.calls[1]!.body).toEqual(body)
    expect(h.session.state.status).toBe('signed-in')
    expect(h.ticking()).toBe(true)
  })

  it('a cancelled passkey ceremony does not sign in', async () => {
    const h = deps(
      { '/api/login/passkey/options': () => ({ challenge: 'chal', rpId: 'localhost', timeout: 1, userVerification: 'required' }) },
      async () => {
        throw new Error('cancelled')
      },
    )
    await expect(h.session.loginPasskey()).rejects.toThrow('cancelled')
    expect(h.calls.map((c) => c.path)).toEqual(['/api/login/passkey/options'])
    expect(h.session.state.status).not.toBe('signed-in')
  })
})
