<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import type { Remediation, WebhookStatus } from '../../api/types'
import {
  DEFAULT_MIN_LEVEL,
  defaultURLFile,
  NOTIFICATION_EVENTS,
  NOTIFICATION_LEVELS,
  saveWebhook,
  suggestWebhookName,
  testWebhookDraft,
  WEBHOOK_TYPES,
  webhookConfig,
  webhookEntry,
} from '../../domain/notifications'
import { remediationOf } from '../../domain/permissions'
import type { WebhookConfig, WebhookType } from '../../domain/types'
import { validateDocument } from '../../domain/validation'
import FixHint from '../shared/FixHint.vue'
import { secretErrorText } from '../storage/secretError'
import CustomWebhookFields from './CustomWebhookFields.vue'
import { webhookErrorText } from './webhookError'

// Adds or edits one webhook: fill in, test, save. A test writes nothing;
// saving writes the URL file and this webhook's config.yaml entry.

const props = defineProps<{
  /** The webhook to edit; omitted for a new one. */
  webhook?: WebhookStatus
  /** The other webhooks (names and URL files must be unique). */
  others: WebhookStatus[]
}>()
const emit = defineEmits<{ saved: []; cancel: [] }>()

// The webhook as it was when the form opened: a later reload of the page
// must not move the version the save is checked against.
const original = props.webhook
const names = computed(() => props.others.map((h) => h.name))

function newWebhook(): WebhookConfig {
  const name = suggestWebhookName('discord', names.value)
  return { name, type: 'discord', url_file: defaultURLFile(name), min_level: DEFAULT_MIN_LEVEL }
}

const hook = ref<WebhookConfig>(original ? webhookConfig(original) : newWebhook())
const url = ref('')
const headers = ref('')
const advanced = ref<string[]>([])
const testing = ref(false)
const saving = ref(false)
const error = ref('')
const result = ref<{ ok: boolean; message: string; fix?: Remediation | null } | null>(null)
/** The content of the last test that was sent. */
const tested = ref('')

const typeInfo = computed(() => WEBHOOK_TYPES.find((t) => t.value === hook.value.type))
const urlFile = original?.url_file
const moved = computed(() => !original || hook.value.url_file !== (urlFile?.path ?? ''))
const hasURL = computed(() => url.value.trim() !== '')
/** The saved URL is used while none is entered. */
const keepsURL = computed(() => !hasURL.value && !moved.value && !!urlFile?.exists)

const problem = computed(() => {
  const webhooks = [...props.others.map(webhookConfig), hook.value]
  const prefix = `alert.webhooks[${webhooks.length - 1}]`
  const issue = validateDocument({
    kind: 'global', value: { version: 1, host_id: 'h', repository: '/r', alert: { webhooks } },
  }).find((i) => i.path.startsWith(prefix))
  if (issue) return issue.message
  if (headers.value.trim() && !hasURL.value) return '標頭與網址存在同一個檔案，修改標頭時請重新輸入網址'
  if (original && moved.value && !hasURL.value) return '更換網址檔路徑時請重新輸入網址'
  return ''
})
const canTest = computed(() => !problem.value && (hasURL.value || keepsURL.value))
const canSave = computed(() => !problem.value && (hasURL.value || !moved.value))

const draft = computed(() => ({ webhook: hook.value, url: url.value.trim(), headers: headers.value.trim() }))
const fingerprint = computed(() => JSON.stringify({ ...draft.value, webhook: webhookEntry(hook.value) }))
const testedNow = computed(() => result.value?.ok === true && tested.value === fingerprint.value)

/** The suggested url_file of a new webhook follows its name until edited. */
function rename(name: string): void {
  if (!original && hook.value.url_file === defaultURLFile(hook.value.name)) hook.value.url_file = defaultURLFile(name)
  hook.value.name = name
}

/** The suggested name of a new webhook follows its type until edited. */
function changeType(type: WebhookType): void {
  if (!original && hook.value.name === suggestWebhookName(hook.value.type, names.value)) {
    rename(suggestWebhookName(type, names.value))
  }
  hook.value.type = type
}

async function test(): Promise<void> {
  result.value = null
  testing.value = true
  const sent = fingerprint.value
  try {
    const r = await testWebhookDraft(draft.value, original?.name)
    tested.value = sent
    result.value = r.ok
      ? { ok: true, message: '已送出測試通知，請到對應的頻道確認。' }
      : { ok: false, message: r.error ?? '傳送失敗', fix: remediationOf(r) }
  } catch (e) {
    const message = secretErrorText(e)
    if (message) result.value = { ok: false, message }
  } finally {
    testing.value = false
  }
}

async function save(): Promise<void> {
  if (!canSave.value || saving.value) return
  error.value = ''
  saving.value = true
  try {
    await saveWebhook(draft.value, original)
    ElMessage.success(`已儲存 ${hook.value.name}`)
    emit('saved')
  } catch (e) {
    error.value = webhookErrorText(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="panel webhook-form">
    <div class="section-heading">
      <h3>{{ original ? `編輯 ${original.name}` : '新增通知' }}</h3>
    </div>
    <el-form label-position="top" @submit.prevent="save">
      <el-form-item label="類型">
        <el-select :model-value="hook.type" aria-label="類型" @update:model-value="changeType">
          <el-option v-for="t in WEBHOOK_TYPES" :key="t.value" :label="t.label" :value="t.value" />
        </el-select>
      </el-form-item>
      <el-form-item label="Webhook 網址">
        <el-input
          v-model="url"
          type="password"
          show-password
          autocomplete="off"
          aria-label="Webhook 網址"
          :placeholder="urlFile?.exists && !moved ? '已設定，留空沿用' : typeInfo?.placeholder"
        />
        <div class="field-help">{{ typeInfo?.hint }}</div>
      </el-form-item>
      <div class="form-grid">
        <el-form-item label="名稱">
          <el-input :model-value="hook.name" aria-label="名稱" @update:model-value="rename" />
        </el-form-item>
        <el-form-item label="通知時機">
          <el-select v-model="hook.min_level" aria-label="通知時機">
            <el-option v-for="l in NOTIFICATION_LEVELS" :key="l.value" :label="l.label" :value="l.value" />
          </el-select>
        </el-form-item>
      </div>

      <CustomWebhookFields v-if="hook.type === 'custom'" v-model="hook" />

      <el-collapse v-model="advanced">
        <el-collapse-item title="進階：指定事件、HTTP 標頭、網址檔路徑" name="advanced">
          <el-form-item label="只通知這些事件（留空＝所有符合通知時機的事件）">
            <el-select
              :model-value="hook.events ?? []"
              multiple
              clearable
              placeholder="全部事件"
              aria-label="事件"
              @update:model-value="hook.events = $event"
            >
              <el-option
                v-for="e in NOTIFICATION_EVENTS"
                :key="e.name"
                :label="`${e.label}（${e.name}）`"
                :value="e.name"
              />
            </el-select>
          </el-form-item>
          <el-form-item label="HTTP 標頭（選填，與網址一起保存為祕密）">
            <el-input
              v-model="headers"
              type="textarea"
              :autosize="{ minRows: 2, maxRows: 6 }"
              class="mono-input"
              autocomplete="off"
              aria-label="HTTP 標頭"
              placeholder="Authorization: Bearer …&#10;X-Api-Key: …"
            />
            <div class="field-help">
              每行一個 <code>Name: value</code>。重新輸入網址時，原有的標頭也要一起重填。
            </div>
          </el-form-item>
          <el-form-item label="網址檔路徑（自動建立，root 擁有、0600）">
            <el-input v-model="hook.url_file" aria-label="網址檔路徑" />
          </el-form-item>
        </el-collapse-item>
      </el-collapse>

      <div class="button-row top-gap">
        <el-button :loading="testing" :disabled="!canTest" @click="test">傳送測試通知</el-button>
        <el-button type="primary" native-type="submit" :loading="saving" :disabled="!canSave">儲存</el-button>
        <el-button :disabled="saving" @click="emit('cancel')">取消</el-button>
      </div>
      <p class="field-help" role="status">
        <template v-if="problem">{{ problem }}</template>
        <template v-else-if="moved && !hasURL">請先輸入網址。測試不會儲存任何設定。</template>
        <template v-else-if="testedNow">目前的內容已測試，可以儲存。</template>
        <template v-else>目前的內容還沒測試成功，建議先傳送測試再儲存。測試不會儲存任何設定。</template>
      </p>
      <el-alert
        v-if="result"
        :title="result.message"
        :type="result.ok ? 'success' : 'error'"
        :closable="false"
        show-icon
      >
        <FixHint :remediation="result.fix" />
      </el-alert>
      <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    </el-form>
  </section>
</template>
