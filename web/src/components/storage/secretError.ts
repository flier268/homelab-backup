import { ApiError } from '../../api/client'

/** The message to show for a failed secret write ('' for an ended session). */
export function secretErrorText(e: unknown): string {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : String(e)
  switch (e.status) {
    case 401:
      return ''
    case 403:
      return e.message === 'wrong password' ? '管理員密碼錯誤' : e.message
    case 409:
      return e.message.includes('not set in config.yaml')
        ? `${e.message}（到設定編輯器的全域設定填寫路徑）`
        : '備份、檢查或維護正在執行，請稍後再試。'
    case 412:
      return '檔案在頁面載入後被修改過，請重新整理後再試。'
    case 422:
      return e.problems.length ? e.problems.join('；') : e.message
    default:
      return e.message
  }
}
