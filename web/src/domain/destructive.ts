// Destructive tasks (restore-apply, snapshot-delete, restore-clean): the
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

export interface Confirmation {
  confirm: string
  adminPassword: string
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
    admin_password: c.adminPassword,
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
    admin_password: c.adminPassword,
  }
}

/** targets: SERVICE/RESTORE_ID entries, or null for every restore. */
export function restoreCleanRequest(targets: string[] | null, c: Confirmation): DestructiveRequest {
  return {
    kind: 'restore-clean',
    targets: targets === null ? ['all'] : [...targets],
    confirm: c.confirm.trim(),
    admin_password: c.adminPassword,
  }
}

/**
 * The backupctl arguments the server will run (internal/web/tasks Argv).
 * restoreDir is the restore's path (restore-apply), when known.
 */
export function destructiveArgv(request: DestructiveRequest, restoreDir?: string): string[] {
  switch (request.kind) {
    case 'restore-apply':
      return ['restore', 'apply', request.services[0], restoreDir ?? `RESTORE_ROOT/${request.services[0]}/${request.restore_id}`, '--yes',
        ...(request.start ? ['--start'] : [])]
    case 'snapshot-delete':
      return ['snapshots', 'delete', request.services[0], request.snapshot, '--yes', ...(request.prune ? ['--prune'] : [])]
    case 'restore-clean':
      if (request.targets.length === 1 && request.targets[0] === 'all') return ['restore', 'clean', '--all', '--yes']
      return ['restore', 'clean', ...request.targets, '--yes']
  }
}

/**
 * Starts a destructive task. Unlike startTask the body is sent as is (it
 * carries the confirmation and the password). Opens the task's page.
 */
export async function startDestructiveTask(
  request: DestructiveRequest,
  send: typeof apiRequest = apiRequest,
): Promise<TaskInfo> {
  const info = await send<TaskInfo>('/api/tasks', { method: 'POST', body: request })
  window.location.hash = routeHash('tasks', info.id)
  return info
}

export interface DestructiveFailure {
  /** Shown in the dialog; empty when nothing should be shown (401). */
  message: string
  /** The administrator password was wrong: empty the field. */
  clearPassword: boolean
}

/** What a failed POST /api/tasks means for the confirmation dialog. */
export function destructiveFailure(e: unknown): DestructiveFailure {
  if (!(e instanceof ApiError)) {
    return { message: e instanceof Error ? e.message : String(e), clearPassword: false }
  }
  switch (e.status) {
    case 401:
      // The session ended; the client already shows the sign-in page.
      return { message: '', clearPassword: false }
    case 403:
      return { message: '管理員密碼錯誤，請重新輸入', clearPassword: true }
    case 422:
      return { message: `確認字不符：${e.message}`, clearPassword: false }
    case 429:
      return {
        message: e.retryAfter !== null
          ? `密碼錯誤次數過多，請 ${e.retryAfter} 秒後再試`
          : `密碼錯誤次數過多，請稍後再試（${e.message}）`,
        clearPassword: true,
      }
    case 409:
      return { message: `目前無法執行：${e.message}`, clearPassword: false }
    case 400:
      return { message: `請求無效：${e.message}`, clearPassword: false }
    default:
      return { message: e.message, clearPassword: false }
  }
}
