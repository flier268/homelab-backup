import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../src/api/client'
import type { SessionInfo } from '../src/api/types'
import { createSession, EXPIRED_NOTICE, type SessionDeps } from '../src/composables/useSession'

const T0 = Date.parse('2026-12-03T12:00:00Z')
const MIN = 60_000

function info(now: number, idleMs = 15 * MIN, absoluteMs = 12 * 60 * MIN): SessionInfo {
  return {
    csrf: 'tok',
    idle_expires_at: new Date(now + idleMs).toISOString(),
    absolute_expires_at: new Date(T0 + absoluteMs).toISOString(),
    idle_timeout_seconds: idleMs / 1000,
    version: '1.3.0',
  }
}

function harness(absoluteMs?: number) {
  let now = T0
  let tickFn: (() => void) | null = null
  const events = new EventTarget()
  const calls: string[] = []
  const request = vi.fn(async (path: string) => {
    calls.push(path)
    if (path === '/api/logout') return undefined
    return info(now, 15 * MIN, absoluteMs)
  }) as unknown as SessionDeps['request']
  const deps: SessionDeps = {
    request,
    now: () => now,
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

  it('warns a minute before the idle timeout and signs out at it', async () => {
    const h = harness()
    await h.session.login('correct horse battery')
    await h.advance(14 * MIN - 1000)
    expect(h.session.state.warning).toBeNull()
    await h.advance(1000)
    expect(h.session.state.warning).toEqual({ reason: 'idle', seconds: 60 })

    await h.advance(60_000)
    expect(h.session.state.status).toBe('signed-out')
    expect(h.session.state.notice).toBe(EXPIRED_NOTICE)
    expect(h.ticking).toBe(false)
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
