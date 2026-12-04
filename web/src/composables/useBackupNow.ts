import { ElMessage, ElMessageBox } from 'element-plus'
import { ref } from 'vue'
import { ApiError } from '../api/client'
import { startTask } from '../domain/tasks'

export function useBackupNow() {
  const starting = ref('')

  async function backupNow(service?: string): Promise<void> {
    if (starting.value) return
    starting.value = service ?? '*'
    // A backup can stop services (consistency mode "stop"), so ask first.
    try {
      await ElMessageBox.confirm(
        service
          ? `現在備份 ${service}？依服務設定，備份期間可能會暫停該服務。`
          : '現在備份全部已啟用的服務？依服務設定，備份期間可能會暫停部分服務。',
        '立即備份',
        { confirmButtonText: '開始備份', cancelButtonText: '取消', type: 'warning' },
      )
    } catch {
      starting.value = ''
      return
    }
    try {
      await startTask({ kind: 'backup', services: service ? [service] : [] })
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 401)) ElMessage.error(e instanceof Error ? e.message : String(e))
    } finally {
      starting.value = ''
    }
  }

  return { starting, backupNow }
}
