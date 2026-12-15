<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import type { Remediation, WebhookStatus } from '../../api/types'
import { formatTime } from '../../domain/format'
import { remediationOf } from '../../domain/permissions'
import {
  deleteWebhook,
  eventLabel,
  levelLabel,
  NOTIFICATION_LEVELS,
  receivedEvents,
  saveWebhook,
  testWebhook,
  webhookConfig,
  webhookTypeLabel,
} from '../../domain/notifications'
import { secretErrorText } from '../storage/secretError'
import FixHint from '../shared/FixHint.vue'
import { webhookErrorText } from './webhookError'

const props = defineProps<{ webhook: WebhookStatus }>()
const emit = defineEmits<{ changed: []; edit: [] }>()

const busy = ref(false)
const testing = ref(false)
const deleting = ref(false)
const deleteFile = ref(false)
const error = ref('')
const testResult = ref<{ ok: boolean; message: string; fix?: Remediation | null } | null>(null)

const file = computed(() => props.webhook.url_file)
const levelTag = computed(() => NOTIFICATION_LEVELS.find((l) => l.value === props.webhook.min_level)?.tag ?? 'info')
const fileTag = computed(() => {
  if (file.value.error) return { type: 'warning' as const, text: '網址檔需要修正' }
  return file.value.exists ? { type: 'success' as const, text: '網址已設定' } : { type: 'danger' as const, text: '尚未設定網址' }
})
const received = computed(() => receivedEvents(props.webhook.min_level, props.webhook.events))

/** Runs one write; the page reloads after it. */
async function write(action: () => Promise<void>): Promise<void> {
  error.value = ''
  busy.value = true
  try {
    await action()
    emit('changed')
  } catch (e) {
    error.value = webhookErrorText(e)
  } finally {
    busy.value = false
  }
}

function toggle(): Promise<void> {
  const { webhook } = props
  return write(async () => {
    await saveWebhook(
      { webhook: { ...webhookConfig(webhook), enabled: !webhook.enabled }, url: '', headers: '' }, webhook,
    )
  })
}

function remove(): Promise<void> {
  const { webhook } = props
  return write(async () => {
    const withFile = deleteFile.value
    deleting.value = false
    const done = await deleteWebhook(webhook, withFile)
    if (done.url_file_error) ElMessage.warning(`已刪除 ${webhook.name}，但網址檔沒有刪除：${done.url_file_error}`)
    else ElMessage.success(`已刪除 ${webhook.name}`)
  })
}

function askRemove(): void {
  deleteFile.value = false
  deleting.value = true
}

async function test(): Promise<void> {
  testResult.value = null
  testing.value = true
  try {
    const result = await testWebhook(props.webhook.name)
    testResult.value = result.ok
      ? { ok: true, message: '已送出測試通知，請到對應的頻道確認。' }
      : { ok: false, message: result.error ?? '傳送失敗', fix: remediationOf(result) }
  } catch (e) {
    const message = secretErrorText(e)
    if (message) testResult.value = { ok: false, message }
  } finally {
    testing.value = false
  }
}
</script>

<template>
  <section class="panel">
    <div class="section-heading">
      <div>
        <p class="eyebrow">{{ webhookTypeLabel(webhook.type) }}</p>
        <h3>{{ webhook.name }}</h3>
      </div>
      <div class="button-row">
        <el-tag v-if="!webhook.enabled" type="info">已停用</el-tag>
        <el-tag :type="levelTag">{{ levelLabel(webhook.min_level) }}</el-tag>
        <el-tag :type="fileTag.type">{{ fileTag.text }}</el-tag>
      </div>
    </div>
    <p v-if="file.modified_at" class="muted small">網址更新於 {{ formatTime(file.modified_at) }}</p>
    <el-alert v-if="file.error" :title="file.error" type="error" :closable="false" show-icon>
      <FixHint :remediation="file" />
    </el-alert>
    <p class="small">
      <span class="muted">會收到：</span>
      <template v-if="webhook.enabled && received.length">
        <el-tag v-for="e in received" :key="e" size="small" class="event-tag" :title="e">{{ eventLabel(e) }}</el-tag>
      </template>
      <span v-else class="muted">（沒有任何事件）</span>
    </p>
    <div class="button-row top-gap">
      <el-button type="primary" :disabled="busy" @click="emit('edit')">編輯</el-button>
      <el-button :loading="testing" :disabled="!file.exists" @click="test">傳送測試通知</el-button>
      <el-button :loading="busy" @click="toggle">{{ webhook.enabled ? '停用' : '啟用' }}</el-button>
      <el-button type="danger" plain :disabled="busy" @click="askRemove">刪除</el-button>
    </div>
    <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    <el-alert
      v-if="testResult"
      class="top-gap"
      :title="testResult.message"
      :type="testResult.ok ? 'success' : 'error'"
      :closable="false"
      show-icon
    >
      <FixHint :remediation="testResult.fix" />
    </el-alert>

    <el-dialog v-model="deleting" :title="`刪除 ${webhook.name}？`" width="min(480px, 94vw)">
      <p>刪除後不會再送出通知到這個 webhook。</p>
      <el-checkbox v-model="deleteFile">一併刪除網址檔與它的舊版本</el-checkbox>
      <p class="muted small">{{ file.path }}</p>
      <template #footer>
        <el-button @click="deleting = false">取消</el-button>
        <el-button type="danger" @click="remove">確認刪除</el-button>
      </template>
    </el-dialog>
  </section>
</template>
