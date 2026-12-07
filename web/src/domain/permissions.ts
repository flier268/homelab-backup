// The commands that repair the owner or mode of a service's control files
// (internal/web/permissions.go), shown in a dialog for the operator to run,
// and the single suggested fix any other failed check carries
// (suggested_command / suggested_action).
//
// Design rule (DEVELOPMENT.md): a failed permission or ownership check is
// never shown as a bare error. The page shows the fix next to the error
// (FixHint), or the dialog below when an action is refused.

import { ElButton, ElMessage, ElMessageBox } from 'element-plus'
import { h } from 'vue'
import { ApiError } from '../api/client'
import type { PermissionFix, Remediation } from '../api/types'

/** The suggested fix an error or API field carries, or null. */
export function remediationOf(value: unknown): Remediation | null {
  const source = (value instanceof ApiError ? value.details : value) as Remediation | null | undefined
  if (!source || typeof source !== 'object') return null
  const command = typeof source.suggested_command === 'string' ? source.suggested_command : ''
  const action = typeof source.suggested_action === 'string' ? source.suggested_action : ''
  if (command) return { suggested_command: command }
  if (action) return { suggested_action: action }
  return null
}

/** The fix an API answer carries, or null when it is another problem. */
export function permissionFixOf(value: unknown): PermissionFix | null {
  const source = (value instanceof ApiError ? value.details : value) as PermissionFix | null | undefined
  return source && typeof source === 'object' && (source.fix_commands?.length || source.manual_review)
    ? { fix_commands: source.fix_commands, manual_review: source.manual_review }
    : null
}

export async function copy(text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    ElMessage.success('指令已複製')
  } catch {
    ElMessage.warning('瀏覽器不允許剪貼簿存取，請手動選取指令')
  }
}

/** Shows the commands; true when the operator wants to try again. */
export async function showPermissionFix(message: string, fix: PermissionFix): Promise<boolean> {
  const commands = (fix.fix_commands ?? []).join('\n')
  const content = [h('p', { class: 'error-text' }, message)]
  if (commands) {
    content.push(
      h('p', '請確認路徑後，在備份主機執行：'),
      h('pre', { class: 'command-preview', style: 'white-space: pre-wrap; overflow-wrap: anywhere' }, h('code', commands)),
      h(ElButton, { size: 'small', onClick: () => void copy(commands) }, () => '複製指令'),
      h('p', { class: 'muted small' },
        '只調整列出的項目，不會遞迴變更資料。之後一般帳號可能需要 sudo 才能修改；若容器會直接寫入這些項目，請先確認不受影響。'),
    )
  }
  if (fix.manual_review) {
    content.push(h('p', 'services_root 的上層目錄權限也不符合要求。它可能與其他程式共用，因此不提供指令；請手動檢查，或把 services_root 移到其他位置。'))
  }
  try {
    await ElMessageBox({
      title: '需要調整擁有者或權限',
      message: h('div', content),
      customStyle: { maxWidth: 'min(720px, 94vw)', width: '720px' },
      showCancelButton: true,
      confirmButtonText: '重試',
      cancelButtonText: '關閉',
      closeOnClickModal: false,
    })
    return true
  } catch {
    return false
  }
}

let open: string | null = null

/**
 * Shows how to fix a refused action. While the same fix is on screen a
 * second refusal (a retry, another card) does not open another dialog.
 */
export async function showRemediation(message: string, fix: Remediation): Promise<void> {
  const key = fix.suggested_command || fix.suggested_action || ''
  if (open === key) return
  open = key
  const content = [h('p', { class: 'error-text' }, message)]
  if (fix.suggested_command) {
    content.push(
      h('p', '請在備份主機執行下列指令，完成後再試一次：'),
      h('pre', { class: 'command-preview', style: 'white-space: pre-wrap; overflow-wrap: anywhere' },
        h('code', fix.suggested_command)),
      h(ElButton, { size: 'small', onClick: () => void copy(fix.suggested_command!) }, () => '複製指令'),
    )
  } else if (fix.suggested_action) {
    content.push(h('p', fix.suggested_action))
  }
  try {
    await ElMessageBox.alert(h('div', content), '需要調整擁有者或權限', {
      customStyle: { maxWidth: 'min(720px, 94vw)', width: '720px' },
      confirmButtonText: '知道了',
    })
  } catch {
    // closed
  } finally {
    open = null
  }
}
