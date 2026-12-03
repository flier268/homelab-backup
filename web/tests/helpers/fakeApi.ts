import { vi } from 'vitest'
import type { Dashboard, SessionInfo } from '../../src/api/types'

export interface RecordedRequest {
  path: string
  method: string
  headers: Record<string, string>
  body: unknown
}

type Handler = (request: RecordedRequest) => {
  status: number
  body?: unknown
  /** A raw (non-JSON) body. */
  text?: string
  headers?: Record<string, string>
}

export function sessionInfo(overrides: Partial<SessionInfo> = {}): SessionInfo {
  return {
    csrf: 'csrf-token',
    idle_expires_at: new Date(Date.now() + 15 * 60_000).toISOString(),
    absolute_expires_at: new Date(Date.now() + 12 * 3600_000).toISOString(),
    idle_timeout_seconds: 900,
    version: '1.3.0',
    ...overrides,
  }
}

export function dashboardFixture(overrides: Partial<Dashboard> = {}): Dashboard {
  return {
    now: '2026-12-03T12:00:00Z',
    version: '1.3.0',
    host_id: 'server-a',
    repository: 'rest:https://backup:***@nas.lan:8000/server-a',
    config_error: null,
    lock: null,
    lock_error: null,
    services: [
      {
        service: 'nextcloud', name: 'Nextcloud', path: '/srv/stacks/nextcloud/backup.yaml', enabled: true,
        cron: '0 3 * * *', schedule_enabled: true, due: false, schedule_status: 'next 2026-12-04T03:00+00:00',
        next_run_at: '2026-12-04T03:00:00Z', last_result: 'success', last_success_at: '2026-12-03T03:00:00Z',
        last_attempt_at: '2026-12-03T03:00:00Z', last_duration_seconds: 42.5, last_error: null,
        last_retention_error: null, stale: false, last_success_age_seconds: 32400, max_success_age_seconds: 176400, error: null,
      },
      {
        service: 'gitea', name: '', path: '/srv/stacks/gitea/backup.yaml', enabled: true,
        cron: '30 2 * * *', schedule_enabled: true, due: true, schedule_status: 'missed 2026-12-02T02:30+00:00',
        next_run_at: null, last_result: 'failed', last_success_at: '2026-11-28T02:30:00Z',
        last_attempt_at: '2026-12-02T02:30:00Z', last_duration_seconds: 3, last_error: 'restic backup failed',
        last_retention_error: null, stale: true, last_success_age_seconds: 466200, max_success_age_seconds: 176400, error: null,
      },
    ],
    manifest_errors: [{ path: '/srv/stacks/broken/backup.yaml', error: 'service must be a string' }],
    units: [
      { unit: 'homelab-backup.timer', active_state: 'inactive', sub_state: 'dead', unit_file_state: 'disabled', result: 'success', next_run: '', last_run: '' },
      { unit: 'homelab-backup-check.timer', active_state: 'active', sub_state: 'waiting', unit_file_state: 'enabled', result: 'success', next_run: 'Sun 2026-12-06 04:00:00 UTC', last_run: '' },
    ],
    units_error: null,
    ...overrides,
  }
}

/** Installs a fetch mock; handlers are keyed by "METHOD /path" (query ignored). */
export function installFakeApi(handlers: Record<string, Handler>) {
  const requests: RecordedRequest[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = String(input)
    const path = url.replace(/^https?:\/\/[^/]+/, '')
    const method = init.method ?? 'GET'
    const headers = { ...(init.headers as Record<string, string> | undefined) }
    const request: RecordedRequest = {
      path,
      method,
      headers,
      body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
    }
    requests.push(request)
    const handler = handlers[`${method} ${path.split('?')[0]}`]
    const result = handler ? handler(request) : { status: 404, body: { error: 'no such API endpoint' } }
    if (result.text !== undefined) {
      return new Response(result.text, { status: result.status, headers: { 'Content-Type': 'text/plain', ...result.headers } })
    }
    return new Response(result.body === undefined ? null : JSON.stringify(result.body), {
      status: result.status,
      headers: { 'Content-Type': 'application/json', ...result.headers },
    })
  })
  vi.stubGlobal('fetch', fetchMock)
  return { requests, fetchMock }
}

export function signedInApi(extra: Record<string, Handler> = {}) {
  return installFakeApi({
    'GET /api/session': () => ({ status: 200, body: sessionInfo() }),
    'POST /api/session/refresh': () => ({ status: 200, body: sessionInfo() }),
    'POST /api/logout': () => ({ status: 204 }),
    'GET /api/dashboard': () => ({ status: 200, body: dashboardFixture() }),
    'GET /api/snapshots': () => ({ status: 200, body: { snapshots: [] } }),
    ...extra,
  })
}
