// Destructive tasks (restore-apply, snapshot-delete, restore-clean,
// restore-install-manifest): the
// request bodies, the word the user must type (internal/web confirmWord)
// and what each API error means in the confirmation dialog.

import { ApiError, apiRequest } from '../api/client'
import type { DestructiveRequest, TaskInfo } from '../api/types'
import { routeHash } from '../composables/useHashNavigation'

/** What the user types to delete downloaded restores. */
export const CLEAN_CONFIRM_WORD = 'delete'

/** The typed text confirms word: an exact match after trimming. */
export function confirmMatches(typed: string, word: string): boolean {
  return word !== '' && typed.trim() === word
}

/**
 * What the dialog collected: the typed word. The administrator password is
 * never sent (admin_password ""): the session's confirmation window
 * (POST /api/reauth, /api/reauth/passkey) authorizes the task.
 */
export interface Confirmation {
  confirm: string
}

export function restoreApplyRequest(
  service: string,
  restoreId: string,
  start: boolean,
  c: Confirmation,
): DestructiveRequest {
  return {
    kind: 'restore-apply',
    services: [service],
    restore_id: restoreId,
    start,
    confirm: c.confirm.trim(),
    admin_password: '',
  }
}

export function snapshotDeleteRequest(
  service: string,
  snapshot: string,
  prune: boolean,
  c: Confirmation,
): DestructiveRequest {
  return {
    kind: 'snapshot-delete',
    services: [service],
    snapshot,
    prune,
    confirm: c.confirm.trim(),
    admin_password: '',
  }
}

/** Installs the reviewed _meta/backup.yaml (sha256) of a downloaded restore. */
export function restoreInstallManifestRequest(
  service: string,
  restoreId: string,
  sha256: string,
  c: Confirmation,
): DestructiveRequest {
  return {
    kind: 'restore-install-manifest',
    services: [service],
    restore_id: restoreId,
    sha256,
    confirm: c.confirm.trim(),
    admin_password: '',
  }
}

/** targets: SERVICE/RESTORE_ID entries, or null for every restore. */
export function restoreCleanRequest(targets: string[] | null, c: Confirmation): DestructiveRequest {
  return {
    kind: 'restore-clean',
    targets: targets === null ? ['all'] : [...targets],
    confirm: c.confirm.trim(),
    admin_password: '',
  }
}

/**
 * The backupctl arguments the server will run (internal/web/tasks Argv).
 * restoreDir is the restore's path (restore-apply, restore-install-manifest),
 * when known.
 */
export function destructiveArgv(request: DestructiveRequest, restoreDir?: string): string[] {
  switch (request.kind) {
    case 'restore-apply':
      return ['restore', 'apply', request.services[0], restoreDir ?? `RESTORE_ROOT/${request.services[0]}/${request.restore_id}`, '--yes',
        ...(request.start ? ['--start'] : [])]
    case 'restore-install-manifest':
      return ['restore', 'install-manifest', request.services[0],
        restoreDir ?? `RESTORE_ROOT/${request.services[0]}/${request.restore_id}`, '--sha256', request.sha256, '--yes']
    case 'snapshot-delete':
      return ['snapshots', 'delete', request.services[0], request.snapshot, '--yes', ...(request.prune ? ['--prune'] : [])]
    case 'restore-clean':
      if (request.targets.length === 1 && request.targets[0] === 'all') return ['restore', 'clean', '--all', '--yes']
      return ['restore', 'clean', ...request.targets, '--yes']
  }
}

/**
 * Starts a destructive task. Unlike startTask the body is sent as is (it
 * carries the confirmation). Opens the task's page.
 */
export async function startDestructiveTask(
  request: DestructiveRequest,
  send: typeof apiRequest = apiRequest,
): Promise<TaskInfo> {
  const info = await send<TaskInfo>('/api/tasks', { method: 'POST', body: request })
  window.location.hash = routeHash('tasks', info.id)
  return info
}

/**
 * What a failed POST /api/tasks means for the confirmation dialog ("" when
 * nothing should be shown: 401). reauth_required is handled before (the
 * dialog asks for the identity).
 */
export function destructiveFailure(e: unknown): string {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : String(e)
  switch (e.status) {
    case 401:
      // The session ended; the client already shows the sign-in page.
      return ''
    case 403:
      return `已拒絕：${e.message}`
    case 422:
      return `確認字不符：${e.message}`
    case 429:
      return e.retryAfter !== null ? `錯誤次數過多，請 ${e.retryAfter} 秒後再試` : `錯誤次數過多，請稍後再試（${e.message}）`
    case 409:
      return `目前無法執行：${e.message}`
    case 400:
      return `請求無效：${e.message}`
    default:
      return e.message
  }
}
