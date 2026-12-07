<script setup lang="ts">
import { computed, ref } from 'vue'
import type { Remediation } from '../../api/types'
import type { WebhookConfig } from '../../domain/types'
import {
  CUSTOM_BODY_EXAMPLE,
  CUSTOM_METHODS,
  DEFAULT_MIN_LEVEL,
  defaultURLFile,
  NOTIFICATION_EVENTS,
  NOTIFICATION_LEVELS,
  TEMPLATE_FIELDS,
  TEMPLATE_FUNCTIONS,
  testWebhook,
  WEBHOOK_NAME_PATTERN,
  WEBHOOK_TYPES,
} from '../../domain/notifications'
import { remediationOf } from '../../domain/permissions'
import FixHint from '../shared/FixHint.vue'
import { secretErrorText } from '../storage/secretError'

const hook = defineModel<WebhookConfig>({ required: true })
const emit = defineEmits<{ remove: [] }>()

const testing = ref(false)
const result = ref<{ ok: boolean; message: string; fix?: Remediation | null } | null>(null)

const hint = computed(() => WEBHOOK_TYPES.find((t) => t.value === hook.value.type)?.hint ?? '')
const isCustom = computed(() => hook.value.type === 'custom')
const canTest = computed(() => WEBHOOK_NAME_PATTERN.test(hook.value.name))

/** Keeps the suggested url_file in step with the name until it is edited. */
function rename(name: string): void {
  if (hook.value.url_file === defaultURLFile(hook.value.name)) hook.value.url_file = defaultURLFile(name)
  hook.value.name = name
}

function fieldTag(name: string): string {
  return '{{.' + name + '}}'
}

function useExample(): void {
  hook.value.body = CUSTOM_BODY_EXAMPLE
  hook.value.content_type ||= 'application/json'
}

/** Sends a test with this unsaved draft to the saved webhook's URL. */
async function test(): Promise<void> {
  result.value = null
  testing.value = true
  try {
    const r = await testWebhook(hook.value.name, hook.value)
    result.value = r.ok
      ? { ok: true, message: '已用目前的設定送出測試通知（尚未儲存的變更也包含在內）。' }
      : { ok: false, message: r.error ?? '傳送失敗', fix: remediationOf(r) }
  } catch (e) {
    const message = secretErrorText(e)
    if (message) result.value = { ok: false, message }
  } finally {
    testing.value = false
  }
}
</script>

<template>
  <div class="webhook-editor">
    <el-form label-position="top">
      <div class="form-grid">
        <el-form-item label="名稱">
          <el-input :model-value="hook.name" placeholder="ops-discord" @update:model-value="rename" />
        </el-form-item>
        <el-form-item label="類型">
          <el-select v-model="hook.type">
            <el-option v-for="t in WEBHOOK_TYPES" :key="t.value" :label="t.label" :value="t.value" />
          </el-select>
        </el-form-item>
        <el-form-item label="URL 檔（root 擁有、0600）">
          <el-input v-model="hook.url_file" :placeholder="defaultURLFile(hook.name)" />
        </el-form-item>
        <el-form-item label="最低等級">
          <el-select :model-value="hook.min_level ?? DEFAULT_MIN_LEVEL" @update:model-value="hook.min_level = $event">
            <el-option v-for="l in NOTIFICATION_LEVELS" :key="l.value" :label="l.label" :value="l.value" />
          </el-select>
        </el-form-item>
      </div>
      <el-form-item label="只通知這些事件（留空＝所有達到最低等級的事件）">
        <el-select
          :model-value="hook.events ?? []"
          multiple
          clearable
          placeholder="全部事件"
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
      <p class="field-help">{{ hint }}</p>

      <template v-if="isCustom">
        <div class="form-grid">
          <el-form-item label="HTTP 方法">
            <el-select :model-value="hook.method ?? 'POST'" @update:model-value="hook.method = $event">
              <el-option v-for="m in CUSTOM_METHODS" :key="m" :label="m" :value="m" />
            </el-select>
          </el-form-item>
          <el-form-item v-if="hook.method !== 'GET'" label="Content-Type">
            <el-input v-model="hook.content_type" placeholder="預設 application/json" />
          </el-form-item>
        </div>
        <el-form-item v-if="hook.method !== 'GET'" label="內容範本（Go template；留空則送通用 JSON）">
          <el-input
            v-model="hook.body"
            type="textarea"
            :autosize="{ minRows: 4, maxRows: 14 }"
            class="mono-input"
            placeholder="{&quot;text&quot;: {{json .title}}}"
          />
        </el-form-item>
        <div class="field-help">
          <p>
            可用欄位：
            <code v-for="f in TEMPLATE_FIELDS" :key="f.name" :title="f.label" class="template-field">{{ fieldTag(f.name) }}</code>
          </p>
          <p>
            函式：{{ TEMPLATE_FUNCTIONS }}。JSON 內的字串請用 <code v-pre>{{json .message}}</code>（會自動加引號與跳脫）；
            GET 或網址中的值請在網址範本用 <code v-pre>{{urlquery .title}}</code>、<code v-pre>{{pathescape .title}}</code>。
            需要 token 的標頭（如 Authorization）請在通知頁與網址一起寫入，不要放在這裡。
          </p>
          <el-button v-if="hook.method !== 'GET'" size="small" text type="primary" @click="useExample">
            填入範例
          </el-button>
        </div>
      </template>

      <div class="button-row top-gap">
        <el-switch
          :model-value="hook.enabled !== false"
          active-text="啟用"
          @update:model-value="hook.enabled = Boolean($event)"
        />
        <el-button size="small" :loading="testing" :disabled="!canTest" @click="test">傳送測試</el-button>
        <el-button type="danger" plain size="small" @click="emit('remove')">移除</el-button>
      </div>
      <p class="field-help">測試會使用目前畫面上的設定（含未儲存的修改），網址則來自伺服器上已儲存的同名 webhook。</p>
      <el-alert
        v-if="result"
        :title="result.message"
        :type="result.ok ? 'success' : 'error'"
        :closable="false"
        show-icon
      >
        <FixHint :remediation="result.fix" />
      </el-alert>
    </el-form>
  </div>
</template>
