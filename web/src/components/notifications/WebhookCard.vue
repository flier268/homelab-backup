<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import type { Remediation, WebhookStatus } from '../../api/types'
import { formatTime } from '../../domain/format'
import { remediationOf } from '../../domain/permissions'
import {
  eventLabel,
  levelLabel,
  NOTIFICATION_LEVELS,
  receivedEvents,
  testWebhook,
  WEBHOOK_TYPES,
  webhookTypeLabel,
  writeWebhookURL,
} from '../../domain/notifications'
import { secretErrorText } from '../storage/secretError'
import FixHint from '../shared/FixHint.vue'

const props = defineProps<{ webhook: WebhookStatus }>()
const emit = defineEmits<{ changed: [] }>()

const url = ref('')
const headers = ref('')
const saving = ref(false)
const testing = ref(false)
const error = ref('')
const testResult = ref<{ ok: boolean; message: string; fix?: Remediation | null } | null>(null)

const file = computed(() => props.webhook.url_file)
const typeInfo = computed(() => WEBHOOK_TYPES.find((t) => t.value === props.webhook.type))
const levelTag = computed(() => NOTIFICATION_LEVELS.find((l) => l.value === props.webhook.min_level)?.tag ?? 'info')
const fileTag = computed(() => {
  if (file.value.error) return { type: 'warning' as const, text: '網址檔需要修正' }
  return file.value.exists ? { type: 'success' as const, text: '網址已設定' } : { type: 'danger' as const, text: '尚未設定網址' }
})
const received = computed(() => receivedEvents(props.webhook.min_level, props.webhook.events))

async function save(): Promise<void> {
  error.value = ''
  saving.value = true
  try {
    await writeWebhookURL(props.webhook.name, url.value, headers.value, file.value.version)
    url.value = ''
    headers.value = ''
    ElMessage.success(`已寫入 ${props.webhook.name} 的網址`)
    emit('changed')
  } catch (e) {
    error.value = secretErrorText(e)
  } finally {
    saving.value = false
  }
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
    <p class="muted small">
      {{ file.path }}
      <template v-if="file.modified_at">· 修改於 {{ formatTime(file.modified_at) }}</template>
    </p>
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
    <el-form label-position="top" class="top-gap" @submit.prevent="save">
      <el-form-item :label="file.exists ? '取代網址' : 'Webhook 網址'">
        <el-input
          v-model="url"
          type="password"
          show-password
          autocomplete="off"
          :placeholder="typeInfo?.placeholder"
        />
        <div class="field-help">{{ typeInfo?.hint }}</div>
      </el-form-item>
      <el-form-item label="額外 HTTP 標頭（選填，與網址一起保存為祕密）">
        <el-input
          v-model="headers"
          type="textarea"
          :autosize="{ minRows: 2, maxRows: 6 }"
          class="mono-input"
          autocomplete="off"
          placeholder="Authorization: Bearer …&#10;X-Api-Key: …"
        />
        <div class="field-help">
          每行一個 <code>Name: value</code>。寫入會取代整個 URL 檔，原有的標頭需要重新填寫。
        </div>
      </el-form-item>
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <div class="button-row">
        <el-button type="primary" native-type="submit" :loading="saving" :disabled="!url.trim()">
          {{ file.exists ? '取代網址' : '寫入網址' }}
        </el-button>
        <el-button :loading="testing" :disabled="!file.exists" @click="test">傳送測試通知</el-button>
      </div>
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
    </el-form>
  </section>
</template>
