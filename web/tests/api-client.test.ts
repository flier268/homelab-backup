import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiRequest, configureClient, onRemediation } from '../src/api/client'
import { reauthRequired } from '../src/domain/mfa'
import { installFakeApi } from './helpers/fakeApi'

afterEach(() => {
  vi.unstubAllGlobals()
  configureClient({ csrf: () => null, onUnauthorized: () => {} })
  onRemediation(null)
})

describe('apiRequest', () => {
  it('hands every refused request that says how to fix it to the remediation handler', async () => {
    const handler = vi.fn()
    onRemediation(handler)
    const refused = {
      status: 503,
      body: {
        error: 'the configuration cannot be loaded: control file must not be writable by group/others',
        suggested_command: 'sudo chmod go-w -- /etc/homelab-backup/config.yaml',
      },
    }
    installFakeApi({
      'GET /api/snapshots': () => refused,
      'GET /api/dashboard': () => refused,
      'GET /api/storage': () => ({ status: 500, body: { error: 'disk full' } }),
    })
    const error = (await apiRequest('/api/snapshots').catch((e: unknown) => e)) as ApiError
    expect(error.details.suggested_command).toBe('sudo chmod go-w -- /etc/homelab-backup/config.yaml')
    expect(handler).toHaveBeenCalledWith(error)
    // Background polls and errors without a fix are left to the page.
    await apiRequest('/api/dashboard', { poll: true }).catch(() => {})
    await apiRequest('/api/storage').catch(() => {})
    expect(handler).toHaveBeenCalledTimes(1)
  })

  it('sends the CSRF token only on requests that change something', async () => {
    configureClient({ csrf: () => 'tok', onUnauthorized: () => {} })
    const { requests } = installFakeApi({
      'GET /api/dashboard': () => ({ status: 200, body: {} }),
      'POST /api/session/refresh': () => ({ status: 200, body: {} }),
    })
    await apiRequest('/api/dashboard')
    await apiRequest('/api/session/refresh', { method: 'POST', body: { a: 1 } })
    expect(requests[0].headers['X-CSRF-Token']).toBeUndefined()
    expect(requests[1].headers['X-CSRF-Token']).toBe('tok')
    expect(requests[1].headers['Content-Type']).toBe('application/json')
    expect(requests[1].body).toEqual({ a: 1 })
  })

  it('marks background refreshes with X-HB-Poll', async () => {
    const { requests } = installFakeApi({ 'GET /api/dashboard': () => ({ status: 200, body: {} }) })
    await apiRequest('/api/dashboard', { poll: true })
    await apiRequest('/api/dashboard')
    expect(requests[0].headers['X-HB-Poll']).toBe('1')
    expect(requests[1].headers['X-HB-Poll']).toBeUndefined()
  })

  it('reports 401 to the session store unless the caller expects it', async () => {
    const onUnauthorized = vi.fn()
    configureClient({ csrf: () => null, onUnauthorized })
    installFakeApi({
      'GET /api/dashboard': () => ({ status: 401, body: { error: 'the session has ended; sign in again' } }),
      'POST /api/login': () => ({ status: 401, body: { error: 'wrong password' } }),
    })
    await expect(apiRequest('/api/dashboard')).rejects.toMatchObject({ status: 401 })
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
    await expect(apiRequest('/api/login', { method: 'POST', allowUnauthorized: true })).rejects.toThrow('wrong password')
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('turns error bodies and Retry-After into ApiError', async () => {
    installFakeApi({
      'POST /api/login': () => ({
        status: 429,
        body: { error: 'too many wrong passwords; try again in 30 seconds' },
        headers: { 'Retry-After': '30' },
      }),
    })
    const error = (await apiRequest('/api/login', { method: 'POST', allowUnauthorized: true }).catch((e: unknown) => e)) as ApiError
    expect(error).toBeInstanceOf(ApiError)
    expect(error.status).toBe(429)
    expect(error.retryAfter).toBe(30)
    expect(error.message).toContain('try again in 30 seconds')
  })

  it('keeps the other fields of an error body (reauth_required)', async () => {
    installFakeApi({
      'POST /api/mfa/totp/disable': () => ({ status: 403, body: { error: 'confirm your password first', reauth_required: true } }),
    })
    const error = (await apiRequest('/api/mfa/totp/disable', { method: 'POST', body: {} }).catch((e: unknown) => e)) as ApiError
    expect(error.message).toBe('confirm your password first')
    expect(error.details).toEqual({ reauth_required: true })
    expect(reauthRequired(error)).toBe(true)
    expect(reauthRequired(new ApiError(403, 'wrong password'))).toBe(false)
  })

  it('returns nothing for 204', async () => {
    installFakeApi({ 'POST /api/logout': () => ({ status: 204 }) })
    await expect(apiRequest('/api/logout', { method: 'POST' })).resolves.toBeUndefined()
  })
})
