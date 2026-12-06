// The rclone remote wizard: rclone's own questions asked one at a time
// through the server (internal/web/rclonewizard.go), an OAuth login
// finished by pasting back the address the login returns to (the
// server reports it as callback_url, taken from rclone's redirect_uri), and the finished
// remote merged into rclone_config.

import { ApiError, apiRequest } from '../api/client'
import type { RcloneProvider, RcloneWizardQuestion, RcloneWizardStep, SecretWritten } from '../api/types'
import { formatLockHolder, isLockBusyError, lockHolderFromError } from './files'

/** A remote name rclone and the server accept (storage.go rcloneName). */
export const RCLONE_REMOTE_NAME = /^[\p{L}\p{N}_.+@]([\p{L}\p{N}_.+@ -]*[\p{L}\p{N}_.+@-])?$/u

/** Why name cannot be a remote name, or ''. */
export function remoteNameProblem(name: string): string {
  if (!name) return '請輸入 remote 名稱。'
  if (/^[- ]/.test(name)) return '名稱不能以 - 或空白開頭。'
  if (name.endsWith(' ')) return '名稱不能以空白結尾。'
  if (!RCLONE_REMOTE_NAME.test(name)) return '名稱只能使用字母、數字、_ . + @ -，以及中間的空白。'
  return ''
}

export type AnswerKind = 'bool' | 'choice' | 'password' | 'text'

/** How a question is answered in the form. */
export function answerKind(q: RcloneWizardQuestion): AnswerKind {
  if (q.type === 'bool') return 'bool'
  if (q.password) return 'password'
  if (q.exclusive && q.examples.length) return 'choice'
  return 'text'
}

/** The answer a question starts with: its default, never a password. */
export function defaultAnswer(q: RcloneWizardQuestion): string {
  if (q.password) return ''
  if (q.type === 'bool') {
    const d = q.default.trim().toLowerCase()
    return d === 'true' || d === 'false' ? d : ''
  }
  return q.default
}

/** Whether the "use the default" shortcut makes sense for q. */
export function hasDefault(q: RcloneWizardQuestion): boolean {
  return !q.password && defaultAnswer(q) !== ''
}

/** Why answer cannot be sent yet, or ''. rclone checks the rest itself. */
export function answerProblem(q: RcloneWizardQuestion, answer: string): string {
  if (/[\r\n]/.test(answer)) return '答案只能有一行。'
  if (q.required && answer === '') return '這一題必須回答。'
  if (q.type === 'bool' && answer !== 'true' && answer !== 'false') return '請選擇是或否。'
  return ''
}

/** Whether rclone waits for the user to log in at step.login_url. */
export function waitsForLogin(step: RcloneWizardStep): boolean {
  return step.question?.name === 'config_token' && !!step.login_url && !!step.callback_url
}

/**
 * Why url is not the address a login returns to (expected: the step's
 * callback_url), or ''. localhost and 127.0.0.1 are the same; the server
 * checks again.
 */
export function callbackProblem(url: string, expected: string): string {
  const u = url.trim()
  if (!u) return '請貼上登入後瀏覽器網址列的完整位址。'
  const hint = `位址應該以 ${expected} 開頭，請從網址列複製完整位址。`
  let pasted: URL
  let want: URL
  try {
    pasted = new URL(u)
    want = new URL(expected)
  } catch {
    return hint
  }
  const loopback = (h: string) => ['localhost', '127.0.0.1', '[::1]'].includes(h)
  const path = (p: string) => p || '/'
  if (pasted.protocol !== 'http:' || !loopback(pasted.hostname) || pasted.port !== want.port || path(pasted.pathname) !== path(want.pathname)) {
    return hint
  }
  return ''
}

/** The message to show for a failed wizard request ('' for an ended session). */
export function wizardErrorText(e: unknown): string {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : String(e)
  switch (e.status) {
    case 401:
      return ''
    case 404:
      return '精靈已結束（閒置超過 15 分鐘或已被取消），請重新開始。'
    case 409:
      if (e.message.includes('not set in config.yaml')) {
        return 'config.yaml 沒有設定 rclone_config，請先到設定編輯器的全域設定填寫路徑。'
      }
      if (e.message.includes('still has questions')) return 'rclone 還有問題沒回答完。'
      if (e.message.includes('moved on')) return '精靈已在其他分頁繼續，已重新載入目前的問題。'
      if (e.message.includes('not waiting for a login')) return 'rclone 目前沒有在等待登入，已重新載入目前的步驟。'
      if (isLockBusyError(e)) return `備份、檢查或維護正在執行${formatLockHolder(lockHolderFromError(e))}，暫時無法寫入 rclone.conf，請稍後再試。`
      return e.message
    case 412:
      return 'rclone.conf 在頁面載入後被修改過，已重新載入，請再按一次寫入。'
    case 422:
      return e.problems.length ? e.problems.join('；') : e.message
    case 503:
      if (e.message.includes('configuration cannot be loaded')) return `無法讀取全域設定：${e.message}`
      return `無法執行 rclone：${e.message}。請改用下方貼上 rclone config show 輸出的方式新增。`
    default:
      return e.message
  }
}

export async function listProviders(): Promise<RcloneProvider[]> {
  return apiRequest<RcloneProvider[]>('/api/rclone/providers')
}

/** Starts (or restarts) the wizard for a new remote. */
export async function startWizard(name: string, backend: string): Promise<RcloneWizardStep> {
  return apiRequest<RcloneWizardStep>('/api/rclone/wizard', { method: 'POST', body: { name, backend } })
}

/** The running wizard's step, or null when none is running. */
export async function currentWizard(): Promise<RcloneWizardStep | null> {
  try {
    return await apiRequest<RcloneWizardStep>('/api/rclone/wizard')
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null
    throw e
  }
}

export async function answerWizard(state: string, result: string): Promise<RcloneWizardStep> {
  return apiRequest<RcloneWizardStep>('/api/rclone/wizard/answer', { method: 'POST', body: { state, result } })
}

/** Sends the address the provider's login redirected the browser to. */
export async function sendLoginCallback(url: string): Promise<RcloneWizardStep> {
  return apiRequest<RcloneWizardStep>('/api/rclone/wizard/callback', { method: 'POST', body: { url: url.trim() } })
}

/** Merges the finished remote into rclone_config (version: its current version). */
export async function finishWizard(version: string): Promise<SecretWritten> {
  return apiRequest<SecretWritten>('/api/rclone/wizard/finish', { method: 'POST', ifMatch: version })
}

export async function cancelWizard(): Promise<void> {
  await apiRequest<void>('/api/rclone/wizard', { method: 'DELETE' })
}
