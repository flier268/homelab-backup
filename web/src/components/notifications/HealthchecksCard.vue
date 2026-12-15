<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import type { HealthchecksStatus, Remediation } from '../../api/types'
import { formatTime } from '../../domain/format'
import {
  DEFAULT_HEALTHCHECKS_FILE,
  deleteHealthchecks,
  healthchecksURLProblem,
  saveHealthchecks,
  testHealthchecks,
} from '../../domain/notifications'
import { remediationOf } from '../../domain/permissions'
import FixHint from '../shared/FixHint.vue'
import { secretErrorText } from '../storage/secretError'
import { webhookErrorText } from './webhookError'

// The healthchecks ping URL: fill in, test, save, like a webhook.

const props = defineProps<{ status: HealthchecksStatus }>()
const emit = defineEmits<{ changed: [] }>()

const file = computed(() => props.status.url_file)
const configured = computed(() => file.value.path !== null)

/** The status when the form opened; null while it is closed. */
const form = ref<HealthchecksStatus | null>(null)
const url = ref('')
const path = ref('')
const advanced = ref<string[]>([])
const testing = ref(false)
const busy = ref(false)
const deleting = ref(false)
const deleteFile = ref(false)
const error = ref('')
const result = ref<{ ok: boolean; message: string; fix?: Remediation | null } | null>(null)
const tested = ref('')

const trimmed = computed(() => url.value.trim())
const problem = computed(() => {
  if (!trimmed.value) return '請先輸入網址。測試不會儲存任何設定。'
  return healthchecksURLProblem(trimmed.value)
    || (path.value.startsWith('/') ? '' : '網址檔路徑必須是絕對路徑')
})

function open(): void {
  form.value = props.status
  url.value = ''
  path.value = file.value.path ?? DEFAULT_HEALTHCHECKS_FILE
  tested.value = ''
  error.value = ''
  result.value = null
}

function close(): void {
  form.value = null
  url.value = ''
  error.value = ''
  result.value = null
}

/** Tests the entered URL, or the saved one while the form is closed. */
async function test(): Promise<void> {
  result.value = null
  testing.value = true
  const sent = form.value ? trimmed.value : ''
  try {
    const r = await testHealthchecks(sent)
    if (r.ok) tested.value = sent
    result.value = r.ok
      ? { ok: true, message: 'healthchecks 已收到測試，可在該檢查的 Events 看到一筆 Log。檢查狀態不會改變，也不會觸發告警。' }
      : {
          ok: false,
          message: `測試失敗：${r.error ?? '未知錯誤'}。請確認網址；自架的舊版 healthchecks 可能沒有測試用的 /log 端點，仍可直接儲存。`,
          fix: remediationOf(r),
        }
  } catch (e) {
    const message = secretErrorText(e)
    if (message) result.value = { ok: false, message }
  } finally {
    testing.value = false
  }
}

async function write(action: () => Promise<void>): Promise<void> {
  error.value = ''
  busy.value = true
  try {
    await action()
    close()
    emit('changed')
  } catch (e) {
    error.value = webhookErrorText(e)
  } finally {
    busy.value = false
  }
}

async function save(): Promise<void> {
  const opened = form.value
  if (!opened || problem.value || busy.value) return
  await write(async () => {
    await saveHealthchecks(trimmed.value, path.value, opened.version)
    ElMessage.success('已儲存 healthchecks')
  })
}

function askRemove(): void {
  deleteFile.value = false
  deleting.value = true
}

async function remove(): Promise<void> {
  deleting.value = false
  await write(async () => {
    const done = await deleteHealthchecks(props.status.version, deleteFile.value)
    if (done.url_file_error) ElMessage.warning(`已移除 healthchecks，但網址檔沒有刪除：${done.url_file_error}`)
    else ElMessage.success('已移除 healthchecks')
  })
}
</script>

<template>
  <section class="panel healthchecks-card">
    <div class="section-heading">
      <div>
        <p class="eyebrow">逾期偵測</p>
        <h3>healthchecks</h3>
      </div>
      <el-tag v-if="!configured" type="info">未設定</el-tag>
      <el-tag v-else-if="file.error" type="warning">網址檔需要修正</el-tag>
      <el-tag v-else :type="file.exists ? 'success' : 'danger'">{{ file.exists ? '網址已設定' : '尚未設定網址' }}</el-tag>
    </div>
    <p class="muted small">
      每 6 小時狀態檢查正常時送出 ping，失敗或逾期時送出 <code>/fail</code>。主機整台停擺而沒有 ping 時，
      healthchecks 也會通知你，這是 webhook 做不到的。建議 period 設為 6 小時、grace 至少 1 小時。
    </p>
    <p v-if="file.modified_at" class="muted small">網址更新於 {{ formatTime(file.modified_at) }}</p>
    <el-alert v-if="file.error" :title="file.error" type="error" :closable="false" show-icon>
      <FixHint :remediation="file" />
    </el-alert>

    <el-form v-if="form" label-position="top" class="top-gap" @submit.prevent="save">
      <el-form-item label="Ping 網址">
        <el-input
          v-model="url"
          type="password"
          show-password
          autocomplete="off"
          aria-label="Ping 網址"
          placeholder="https://hc-ping.com/…"
        />
        <div class="field-help">
          在 healthchecks 的檢查頁面複製 Ping URL；自架服務的網址路徑須含 <code>/ping/</code>，並使用 https。
        </div>
      </el-form-item>
      <el-collapse v-model="advanced">
        <el-collapse-item title="進階：網址檔路徑" name="advanced">
          <el-form-item label="網址檔路徑（自動建立，root 擁有、0600）">
            <el-input v-model="path" aria-label="healthchecks 網址檔路徑" />
          </el-form-item>
        </el-collapse-item>
      </el-collapse>
      <div class="button-row top-gap">
        <el-button :loading="testing" :disabled="!!problem" @click="test">傳送測試</el-button>
        <el-button type="primary" native-type="submit" :loading="busy" :disabled="!!problem">儲存</el-button>
        <el-button :disabled="busy" @click="close">取消</el-button>
      </div>
      <p class="field-help" role="status">
        <template v-if="problem">{{ problem }}</template>
        <template v-else-if="tested === trimmed">這個網址已測試，可以儲存。</template>
        <template v-else>這個網址還沒測試成功，建議先測試再儲存。測試不會儲存任何設定。</template>
      </p>
    </el-form>
    <div v-else class="button-row top-gap">
      <el-button type="primary" :disabled="busy" @click="open">{{ configured ? '更換網址' : '設定' }}</el-button>
      <template v-if="configured">
        <el-button :loading="testing" :disabled="!file.exists" @click="test">傳送測試</el-button>
        <el-button type="danger" plain :loading="busy" @click="askRemove">移除</el-button>
      </template>
    </div>
    <el-alert
      v-if="result"
      class="top-gap"
      :title="result.message"
      :type="result.ok ? 'success' : 'error'"
      :closable="false"
      show-icon
    >
      <FixHint :remediation="result.fix" />
    </el-alert>
    <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />

    <el-dialog v-model="deleting" title="移除 healthchecks？" width="min(480px, 94vw)">
      <p>移除後不會再送出 ping。請一併到 healthchecks 暫停或刪除該檢查，否則它會因為收不到 ping 而告警。</p>
      <el-checkbox v-model="deleteFile">一併刪除網址檔與它的舊版本</el-checkbox>
      <p class="muted small">{{ file.path }}</p>
      <template #footer>
        <el-button @click="deleting = false">取消</el-button>
        <el-button type="danger" @click="remove">確認移除</el-button>
      </template>
    </el-dialog>
  </section>
</template>
