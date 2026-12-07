// Reading and writing config.yaml and backup.yaml on the server
// (internal/web/configfiles.go): If-Match on every write, and the
// outcomes a save can have.

import { ApiError, apiRequest, apiRequestWithETag } from '../api/client'
import type { Dashboard, FileDoc, ManifestList, PermissionFix } from '../api/types'
import { formatTime } from './format'
import { permissionFixOf } from './permissions'

/** The If-Match value of a file that does not exist yet. */
export const ABSENT = 'absent'

/** Where a document lives on the server. */
export type FileTarget = { kind: 'global' } | { kind: 'service'; dir: string }

export function targetPath(target: FileTarget): string {
  return target.kind === 'global'
    ? '/api/config'
    : `/api/manifest?dir=${encodeURIComponent(target.dir)}`
}

export function targetLabel(target: FileTarget): string {
  return target.kind === 'global' ? 'config.yaml' : `${target.dir}/backup.yaml`
}

export async function loadFile(target: FileTarget): Promise<FileDoc> {
  return apiRequest<FileDoc>(targetPath(target))
}

export async function listManifests(): Promise<ManifestList> {
  return apiRequest<ManifestList>('/api/manifests')
}

export async function saveFile(target: FileTarget, content: string, etag: string): Promise<FileDoc> {
  const { data } = await apiRequestWithETag<FileDoc>(targetPath(target), {
    method: 'PUT',
    body: { content },
    ifMatch: etag,
  })
  return data
}

export interface LockHolder {
  pid: number
  started: string
}

export type SaveFailure =
  | { kind: 'stale'; message: string; current: string | null }
  | { kind: 'invalid'; message: string; problems: string[]; fix?: PermissionFix }
  | { kind: 'locked'; message: string; lock: LockHolder | null }
  | { kind: 'signed-out' }
  | { kind: 'other'; message: string; fix?: PermissionFix }

/** Extracts the global lock holder from a 409 error response, if present. */
export function lockHolderFromError(error: ApiError): LockHolder | null {
  const raw = error.details.lock
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const rec = raw as Record<string, unknown>
  const pid = typeof rec.pid === 'number' && Number.isFinite(rec.pid) && rec.pid > 0 ? rec.pid : 0
  const started = typeof rec.started === 'string' ? rec.started : ''
  return pid > 0 || started !== '' ? { pid, started } : null
}

/** Whether a 409 ApiError is caused by the global lock being held. */
export function isLockBusyError(error: ApiError): boolean {
  return error.status === 409 && error.details.lock_busy === true
}

/** Formats lock holder details for display, or "" when unknown. */
export function formatLockHolder(lock: LockHolder | null | undefined): string {
  if (!lock) return ''
  if (lock.pid > 0 && lock.started) return `（PID ${lock.pid}，開始於 ${formatTime(lock.started)}）`
  if (lock.pid > 0) return `（PID ${lock.pid}）`
  if (lock.started) return `（開始於 ${formatTime(lock.started)}）`
  return ''
}

/** What went wrong with a write, for the save panel. */
export function classifySaveError(error: unknown): SaveFailure {
  if (!(error instanceof ApiError)) {
    return { kind: 'other', message: error instanceof Error ? error.message : String(error) }
  }
  const fix = permissionFixOf(error) ?? undefined
  switch (error.status) {
    case 401:
      return { kind: 'signed-out' }
    case 409:
      if (isLockBusyError(error)) {
        return { kind: 'locked', message: error.message, lock: lockHolderFromError(error) }
      }
      return { kind: 'other', message: error.message }
    case 412:
      return { kind: 'stale', message: error.message, current: error.etag }
    case 422:
      return { kind: 'invalid', message: error.message, problems: error.problems, fix }
    default:
      return { kind: 'other', message: error.message, fix }
  }
}

export interface WaitDeps {
  dashboard: () => Promise<Dashboard>
  sleep: (ms: number) => Promise<void>
  cancelled: () => boolean
}

const defaultWait: WaitDeps = {
  dashboard: () => apiRequest<Dashboard>('/api/dashboard', { poll: true }),
  sleep: (ms) => new Promise((resolve) => window.setTimeout(resolve, ms)),
  cancelled: () => false,
}

/**
 * Resolves true once the dashboard shows the global lock free, false when
 * cancelled. Polls with X-HB-Poll so waiting does not keep the session
 * alive; a 401 ends the wait (as cancelled).
 */
export async function waitForLockFree(
  intervalMs = 15_000,
  deps: Partial<WaitDeps> = {},
): Promise<boolean> {
  const d = { ...defaultWait, ...deps }
  for (;;) {
    if (d.cancelled()) return false
    try {
      const dash = await d.dashboard()
      if (!dash.lock) return true
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) return false
    }
    await d.sleep(intervalMs)
  }
}

export interface DiffLine {
  type: 'same' | 'add' | 'remove'
  text: string
}

/** A line diff (longest common subsequence) of before and after. */
export function lineDiff(before: string, after: string): DiffLine[] {
  const a = before === '' ? [] : before.replace(/\n$/, '').split('\n')
  const b = after === '' ? [] : after.replace(/\n$/, '').split('\n')
  const n = a.length
  const m = b.length
  const lcs: number[][] = Array.from({ length: n + 1 }, () => new Array<number>(m + 1).fill(0))
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1])
    }
  }
  const out: DiffLine[] = []
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      out.push({ type: 'same', text: a[i] })
      i++
      j++
    } else if (lcs[i + 1][j] >= lcs[i][j + 1]) {
      out.push({ type: 'remove', text: a[i++] })
    } else {
      out.push({ type: 'add', text: b[j++] })
    }
  }
  while (i < n) out.push({ type: 'remove', text: a[i++] })
  while (j < m) out.push({ type: 'add', text: b[j++] })
  return out
}

/** Whether text has YAML comments, which a whole-form save drops. */
export function hasComments(text: string): boolean {
  return text.split('\n').some((line) => /^\s*#/.test(line) || /\s#\s/.test(line))
}
