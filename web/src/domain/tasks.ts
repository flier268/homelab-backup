// Task kinds, labels and the command a task runs, mirroring
// internal/web/tasks (Argv) so the dialog can preview it.

import { ApiError, apiRequest } from '../api/client'
import type { DestructiveKind, TaskInfo, TaskKind, TaskRequest, TaskStatus } from '../api/types'
import { routeHash } from '../composables/useHashNavigation'
import { formatLockHolder, isLockBusyError, lockHolderFromError } from './files'

export const TASK_KINDS: { kind: TaskKind; label: string; hint: string }[] = [
  { kind: 'backup', label: '立即備份', hint: '不選服務時備份全部已啟用的服務。' },
  { kind: 'validate', label: '檢查設定 validate', hint: '檢查 config.yaml、每個 backup.yaml 與主機環境。' },
  { kind: 'repo-test', label: '測試儲存庫連線', hint: '確認 repository 可連線、密碼正確且已初始化。' },
  { kind: 'repo-check', label: '檢查儲存庫完整性', hint: 'restic check；備份進行中時直接略過。' },
  { kind: 'repo-maintain', label: '套用保留規則並清理', hint: '依各服務的 retention forget，再 prune。' },
  { kind: 'repo-unlock', label: '解除過期鎖', hint: '移除 restic 的過期鎖。' },
  { kind: 'repo-init', label: '初始化儲存庫', hint: '在設定的位置建立新的 restic repository。' },
  { kind: 'restore', label: '下載還原', hint: '只下載到 restore_root，不會覆寫服務資料。' },
]

/** Started only from their own pages, behind ConfirmDestructiveDialog. */
const DESTRUCTIVE_LABELS: Record<DestructiveKind, string> = {
  'restore-apply': '套用還原',
  'snapshot-delete': '刪除快照',
  'restore-clean': '刪除下載的還原',
  'restore-install-manifest': '安裝 backup.yaml',
}

export function kindLabel(kind: TaskKind | DestructiveKind): string {
  return TASK_KINDS.find((k) => k.kind === kind)?.label ?? DESTRUCTIVE_LABELS[kind as DestructiveKind] ?? kind
}

/** The backupctl arguments the server will run for request. */
export function taskArgv(request: TaskRequest): string[] {
  switch (request.kind) {
    case 'backup':
      return ['backup', ...(request.services ?? [])]
    case 'validate':
      return ['validate']
    case 'repo-test':
      return ['repo', 'test']
    case 'repo-init':
      return ['repo', 'init']
    case 'repo-check':
      return ['repo', 'check', '--no-wait']
    case 'repo-maintain':
      return ['repo', 'maintain', '--no-wait', ...(request.dry_run ? ['--dry-run'] : [])]
    case 'repo-unlock':
      return ['repo', 'unlock']
    case 'restore':
      return ['restore', request.services?.[0] ?? 'SERVICE', '--snapshot', request.snapshot || 'latest', '--yes']
  }
}

/** Removes the fields a kind does not take (the server refuses them). */
export function normalizeRequest(request: TaskRequest): TaskRequest {
  const out: TaskRequest = { kind: request.kind }
  if (request.kind === 'backup' && request.services?.length) out.services = [...request.services]
  if (request.kind === 'restore') {
    out.services = request.services?.slice(0, 1) ?? []
    if (request.snapshot && request.snapshot !== 'latest') out.snapshot = request.snapshot
  }
  if (request.kind === 'repo-maintain' && request.dry_run) out.dry_run = true
  return out
}

export function isActive(status: TaskStatus): boolean {
  return status === 'starting' || status === 'running'
}

export function statusTag(status: TaskStatus): { type: 'primary' | 'success' | 'danger' | 'warning' | 'info'; text: string } {
  switch (status) {
    case 'starting':
      return { type: 'primary', text: '啟動中' }
    case 'running':
      return { type: 'primary', text: '執行中' }
    case 'succeeded':
      return { type: 'success', text: '成功' }
    case 'failed':
      return { type: 'danger', text: '失敗' }
    case 'cancelled':
      return { type: 'warning', text: '已取消' }
    case 'lost':
      return { type: 'info', text: '已中斷' }
  }
}

/** Starts a task and opens its page. */
export async function startTask(request: TaskRequest): Promise<TaskInfo> {
  const info = await apiRequest<TaskInfo>('/api/tasks', { method: 'POST', body: normalizeRequest(request) })
  window.location.hash = routeHash('tasks', info.id)
  return info
}

/** Seconds between two ISO times, or null. */
export function elapsedSeconds(from: string | null, to: string | null, now = Date.now()): number | null {
  if (!from) return null
  const start = Date.parse(from)
  const end = to ? Date.parse(to) : now
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null
  return Math.max(0, (end - start) / 1000)
}

export interface TaskRunDeps {
  request: typeof apiRequest
  sleep: (ms: number) => Promise<void>
}

/**
 * Starts a task without leaving the page and resolves with its final
 * state (polled every intervalMs). onUpdate sees every state.
 */
export async function runTask(
  request: TaskRequest,
  onUpdate: (info: TaskInfo) => void = () => {},
  intervalMs = 1500,
  deps: Partial<TaskRunDeps> = {},
): Promise<TaskInfo> {
  const req = deps.request ?? apiRequest
  const sleep = deps.sleep ?? ((ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)))
  let info = await req<TaskInfo>('/api/tasks', { method: 'POST', body: normalizeRequest(request) })
  onUpdate(info)
  while (isActive(info.status)) {
    await sleep(intervalMs)
    info = await req<TaskInfo>(`/api/tasks/${encodeURIComponent(info.id)}`, { poll: true })
    onUpdate(info)
  }
  return info
}

/** The exit status "backupctl repo test" uses for an uninitialised repository. */
export const REPO_TEST_UNINITIALISED = 10

/** The message to show when starting a task fails ("" for an ended session). */
export function taskErrorText(e: unknown): string {
  if (e instanceof ApiError && e.status === 401) return ''
  if (e instanceof ApiError && isLockBusyError(e)) {
    return `備份、檢查或維護正在執行${formatLockHolder(lockHolderFromError(e))}，請於完成後再啟動任務。`
  }
  if (e instanceof ApiError && e.status === 409) return `目前無法啟動任務：${e.message}`
  return e instanceof Error ? e.message : String(e)
}

/** The message to show when toggling a systemd timer fails ("" for an ended session). */
export function timerErrorText(e: unknown): string {
  if (e instanceof ApiError && e.status === 401) return ''
  if (e instanceof ApiError && e.status === 409 && e.message.includes('backup successfully first')) {
    return '請先手動成功執行一次備份，再啟用備份排程。'
  }
  return e instanceof Error ? e.message : String(e)
}
