// Fetch wrapper for the backupctl web API: same-origin cookies, JSON
// bodies, the session's CSRF token on every request that changes
// something, and X-HB-Poll on background refreshes (they must not keep an
// idle session alive).

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly retryAfter: number | null = null,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  body?: unknown
  /** A background refresh: sent with X-HB-Poll: 1. */
  poll?: boolean
  /** Do not report a 401 as an ended session (the sign-in request itself). */
  allowUnauthorized?: boolean
}

interface ClientHooks {
  csrf: () => string | null
  onUnauthorized: () => void
}

let hooks: ClientHooks = { csrf: () => null, onUnauthorized: () => {} }

/** Connects the client to the session store. */
export function configureClient(next: ClientHooks): void {
  hooks = next
}

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const method = options.method ?? 'GET'
  const headers: Record<string, string> = { Accept: 'application/json' }
  let body: string | undefined
  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(options.body)
  }
  if (method !== 'GET') {
    const csrf = hooks.csrf()
    if (csrf) headers['X-CSRF-Token'] = csrf
  }
  if (options.poll) headers['X-HB-Poll'] = '1'

  let response: Response
  try {
    response = await fetch(path, { method, headers, body, credentials: 'same-origin' })
  } catch {
    throw new ApiError(0, '無法連線到伺服器')
  }
  if (response.status === 401 && !options.allowUnauthorized) {
    hooks.onUnauthorized()
  }
  if (!response.ok) {
    let message = `HTTP ${response.status}`
    try {
      const data = (await response.json()) as { error?: unknown }
      if (typeof data.error === 'string' && data.error) message = data.error
    } catch {
      // not JSON; keep the status line
    }
    const retry = Number(response.headers.get('Retry-After'))
    throw new ApiError(response.status, message, Number.isFinite(retry) && retry > 0 ? retry : null)
  }
  if (response.status === 204) return undefined as T
  return (await response.json()) as T
}
