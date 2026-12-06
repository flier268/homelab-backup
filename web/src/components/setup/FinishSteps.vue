<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { ref } from 'vue'
import { apiRequest } from '../../api/client'
import type { TaskInfo } from '../../api/types'
import { routeHash } from '../../composables/useHashNavigation'
import type { SetupStep } from '../../domain/setup'
import { runTask, statusTag } from '../../domain/tasks'
import { secretErrorText } from '../storage/secretError'

defineProps<{ step: SetupStep; services: string[] }>()
const emit = defineEmits<{ changed: [] }>()

const task = ref<TaskInfo | null>(null)
const busy = ref(false)
const error = ref('')

async function backup(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    const info = await runTask({ kind: 'backup' }, (i) => {
      task.value = i
    })
    if (info.exit_code === 0) ElMessage.success('第一次備份完成')
    emit('changed')
  } catch (e) {
    error.value = secretErrorText(e)
  } finally {
    busy.value = false
  }
}

async function enableTimer(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await apiRequest('/api/timers/homelab-backup.timer', { method: 'POST', body: { enabled: true } })
    ElMessage.success('已啟用備份排程')
    emit('changed')
  } catch (e) {
    error.value = secretErrorText(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <section class="panel">
    <template v-if="step === 'service'">
      <h3>建立第一個服務</h3>
      <ol class="small">
        <li>到 <a :href="routeHash('editor', 'overview')">設定編輯器</a>，在「從伺服器開啟」選擇服務目錄的「backup.yaml（新建）」。</li>
        <li>填寫服務識別、排程，並在「備份來源與分組」按「從伺服器檔案建立」挑選要備份的目錄。</li>
        <li>按「儲存到伺服器」，再回到這裡。</li>
      </ol>
      <el-button @click="emit('changed')">重新檢查</el-button>
    </template>
    <template v-else-if="step === 'backup'">
      <h3>第一次備份</h3>
      <p class="muted small">將備份：{{ services.join('、') }}。依服務設定，備份期間可能會暫停服務。</p>
      <el-button type="primary" :loading="busy" @click="backup">立即備份</el-button>
      <div v-if="task" class="top-gap small">
        <el-tag :type="statusTag(task.status).type">{{ statusTag(task.status).text }}</el-tag>
        · <a :href="routeHash('tasks', task.id)">查看輸出</a>
      </div>
    </template>
    <template v-else-if="step === 'timer'">
      <h3>啟用備份排程</h3>
      <p class="muted small">啟用 homelab-backup.timer 後，各服務會依自己的 cron 自動備份。</p>
      <el-button type="primary" :loading="busy" @click="enableTimer">啟用排程</el-button>
    </template>
    <template v-else>
      <h3>設定完成</h3>
      <p class="muted">備份會依排程自動執行。可以在 <a :href="routeHash('dashboard')">儀表板</a> 查看狀態。</p>
    </template>
    <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
  </section>
</template>
