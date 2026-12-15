import { ApiError } from '../../api/client'
import { secretErrorText } from '../storage/secretError'

/** The message to show for a failed write on the notifications page ('' for an ended session). */
export function webhookErrorText(e: unknown): string {
  if (e instanceof ApiError && e.status === 412) {
    return '這個設定在別處被修改過（其他分頁或 CLI），沒有寫入任何內容。請關閉表單、重新整理後再操作一次。'
  }
  if (e instanceof ApiError && e.problems.some((p) => p.includes('cannot be edited in place'))) {
    return 'config.yaml 裡的 alert 區段是單行等特殊寫法，無法就地修改，沒有寫入任何內容。'
      + '請先到設定編輯器開啟 config.yaml 並儲存一次（會改寫成一般格式，註解會消失），或在主機上手動修改。'
  }
  return secretErrorText(e)
}
