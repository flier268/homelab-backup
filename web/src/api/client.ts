// Fetch wrapper for the backupctl web API: same-origin cookies, JSON
// bodies, the session's CSRF token on every request that changes
// something, and X-HB-Poll on background refreshes (they must not keep an
// idle session alive).

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly retryAfter: number | null = null,
    /** The validator's messages of a 422. */
    readonly problems: string[] = [],
    /** The ETag header (412: the file's current version). */
    readonly etag: string | null = null,
    /** The other fields of the JSON error body (e.g. reauth_required). */
    readonly details: Readonly<Record<string, unknown>> = {},
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  body?: unknown
  signal?: AbortSignal
  /** A background refresh: sent with X-HB-Poll: 1. */
  poll?: boolean
  /** Do not report a 401 as an ended session (the sign-in request itself). */
  allowUnauthorized?: boolean
  /** Sent as If-Match: "<version>". */
  ifMatch?: string
}

interface ClientHooks {
  csrf: () => string | null
  onUnauthorized: () => void
}

let hooks: ClientHooks = { csrf: () => null, onUnauthorized: () => {} }

let remediationHandler: ((error: ApiError) => void) | null = null

/**
 * Called with every refused request (not background polls) whose answer
 * says how to fix it (suggested_command / suggested_action): the app shows
 * the fix in a dialog, so no caller can drop it.
 */
export function onRemediation(handler: ((error: ApiError) => void) | null): void {
  remediationHandler = handler
}

/** Connects the client to the session store. */
export function configureClient(next: ClientHooks): void {
  hooks = next
}

/** The ETag header without quotes, or null. */
export function unquoteETag(value: string | null): string | null {
  if (!value) return null
  return value.trim().replace(/^W\//, '').replace(/^"|"$/g, '')
}

async function send(path: string, options: RequestOptions, accept: string): Promise<Response> {
  const method = options.method ?? 'GET'
  const headers: Record<string, string> = { Accept: accept }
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
  if (options.ifMatch !== undefined) headers['If-Match'] = `"${options.ifMatch}"`

  let response: Response
  try {
    response = await fetch(path, { method, headers, body, credentials: 'same-origin', signal: options.signal })
  } catch {
    throw new ApiError(0, '無法連線到伺服器')
  }
  if (response.status === 401 && !options.allowUnauthorized) {
    hooks.onUnauthorized()
  }
  if (!response.ok) {
    let message = `HTTP ${response.status}`
    let problems: string[] = []
    let details: Record<string, unknown> = {}
    try {
      const data = (await response.json()) as { error?: unknown; problems?: unknown }
      if (typeof data.error === 'string' && data.error) message = data.error
      if (Array.isArray(data.problems)) problems = data.problems.filter((p): p is string => typeof p === 'string')
      if (data && typeof data === 'object' && !Array.isArray(data)) {
        const { error: _error, problems: _problems, ...rest } = data as Record<string, unknown>
        details = rest
      }
    } catch {
      // not JSON; keep the status line
    }
    const retry = Number(response.headers.get('Retry-After'))
    const error = new ApiError(
      response.status,
      message,
      Number.isFinite(retry) && retry > 0 ? retry : null,
      problems,
      unquoteETag(response.headers.get('ETag')),
      details,
    )
    if (!options.poll && remediationHandler && (details.suggested_command || details.suggested_action)) {
      remediationHandler(error)
    }
    throw error
  }
  return response
}

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
  return (await apiRequestWithETag<T>(path, options)).data
}

/** apiRequest that also returns the response's ETag. */
export async function apiRequestWithETag<T>(
  path: string,
  options: RequestOptions = {},
): Promise<{ data: T; etag: string | null }> {
  const response = await send(path, options, 'application/json')
  const etag = unquoteETag(response.headers.get('ETag'))
  if (response.status === 204) return { data: undefined as T, etag }
  return { data: (await response.json()) as T, etag }
}

/** A GET whose response is text (GET /api/inventory). */
export async function apiText(path: string, options: RequestOptions = {}): Promise<string> {
  const response = await send(path, options, 'application/x-ndjson, text/plain')
  return response.text()
}
