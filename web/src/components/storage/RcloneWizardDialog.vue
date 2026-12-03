<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { RcloneProvider, RcloneRemote, RcloneWizardStep } from '../../api/types'
import {
  answerWizard,
  cancelWizard,
  currentWizard,
  finishWizard,
  listProviders,
  remoteNameProblem,
  sendLoginCallback,
  startWizard,
  waitsForLogin,
  wizardErrorText,
} from '../../domain/rcloneWizard'
import RcloneLogin from './RcloneLogin.vue'
import RcloneQuestion from './RcloneQuestion.vue'

const props = defineProps<{
  modelValue: boolean
  /** rclone_config's current version (If-Match of the final write). */
  version: string
  remotes: RcloneRemote[]
}>()
const emit = defineEmits<{
  'update:modelValue': [open: boolean]
  /** rclone_config was written or must be reloaded. */
  changed: []
}>()

const providers = ref<RcloneProvider[]>([])
const step = ref<RcloneWizardStep | null>(null)
const name = ref('')
const backend = ref('')
const busy = ref(false)
const loading = ref(false)
const error = ref('')

const nameProblem = computed(() => remoteNameProblem(name.value))
const replaces = (n: string) => props.remotes.some((r) => r.name === n)
const provider = computed(() => providers.value.find((p) => p.name === backend.value))
const phase = computed(() => {
  const s = step.value
  if (!s) return 'start'
  if (s.done) return 'done'
  if (waitsForLogin(s)) return 'login'
  return 'question'
})

async function open(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const [list, current] = await Promise.all([
      providers.value.length ? Promise.resolve(providers.value) : listProviders(),
      currentWizard(),
    ])
    providers.value = list
    step.value = current
    if (current) {
      name.value = current.name
      backend.value = current.backend
    }
  } catch (e) {
    error.value = wizardErrorText(e)
  } finally {
    loading.value = false
  }
}

watch(
  () => props.modelValue,
  (visible) => {
    if (visible) void open()
  },
  { immediate: true },
)

/** Runs a wizard request; returns false when it failed. */
async function run(request: () => Promise<void>, onError?: (e: unknown) => Promise<void>): Promise<boolean> {
  busy.value = true
  error.value = ''
  try {
    await request()
    return true
  } catch (e) {
    error.value = wizardErrorText(e)
    if (e instanceof ApiError && e.status === 404) step.value = null
    else if (onError) await onError(e).catch(() => {})
    return false
  } finally {
    busy.value = false
  }
}

async function reloadStep(): Promise<void> {
  step.value = await currentWizard()
}

async function start(): Promise<void> {
  await run(async () => {
    step.value = await startWizard(name.value, backend.value)
  })
}

async function answer(result: string): Promise<void> {
  const s = step.value
  if (!s) return
  await run(
    async () => {
      step.value = await answerWizard(s.state, result)
    },
    async (e) => {
      if (e instanceof ApiError && e.status === 409) await reloadStep()
    },
  )
}

async function callback(url: string): Promise<void> {
  await run(
    async () => {
      step.value = await sendLoginCallback(url)
    },
    async (e) => {
      // 502: rclone made a new login link; 409: the wizard moved on.
      if (e instanceof ApiError && (e.status === 502 || e.status === 409)) await reloadStep()
    },
  )
}

async function finish(): Promise<void> {
  const remote = step.value?.name ?? ''
  const ok = await run(
    async () => {
      await finishWizard(props.version)
    },
    async (e) => {
      if (e instanceof ApiError && e.status === 412) emit('changed')
    },
  )
  if (ok) {
    ElMessage.success(`已把 remote「${remote}」寫入 rclone.conf`)
    step.value = null
    name.value = ''
    backend.value = ''
    emit('changed')
    emit('update:modelValue', false)
  }
}

/** Back to the first page; the running wizard is replaced on the next start. */
function restart(): void {
  step.value = null
  error.value = ''
}

async function cancel(): Promise<void> {
  // Always: after 「重新開始」 a wizard may still run on the server.
  if (!(await run(cancelWizard))) return
  step.value = null
  name.value = ''
  backend.value = ''
  error.value = ''
  emit('update:modelValue', false)
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    title="精靈新增 rclone remote"
    width="min(720px, 94vw)"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div v-loading="loading">
      <template v-if="phase === 'start'">
        <p class="muted small">
          由伺服器上的 rclone 逐題詢問設定；OneDrive、Google Drive 等需要登入的服務，會在瀏覽器完成登入。
        </p>
        <el-form label-position="top" @submit.prevent>
          <el-form-item label="儲存服務">
            <el-select
              v-model="backend"
              filterable
              class="wizard-full"
              placeholder="搜尋，例如 onedrive、drive、s3"
              aria-label="儲存服務"
            >
              <el-option v-for="p in providers" :key="p.name" :value="p.name" :label="`${p.name} — ${p.description}`" />
            </el-select>
            <p v-if="provider" class="muted small">{{ provider.description }}</p>
          </el-form-item>
          <el-form-item label="remote 名稱">
            <el-input v-model="name" placeholder="例如 onedrive" aria-label="remote 名稱" />
            <p v-if="name && nameProblem" class="small warning-text">{{ nameProblem }}</p>
            <p v-else-if="name && replaces(name)" class="small warning-text">
              已有名為「{{ name }}」的 remote，完成後會取代它。
            </p>
          </el-form-item>
        </el-form>
        <el-button type="primary" :loading="busy" :disabled="!backend || !!nameProblem" @click="start">開始</el-button>
      </template>

      <template v-else-if="step">
        <p class="muted small">
          remote <strong>{{ step.name }}</strong>（{{ step.backend }}）
          <el-button v-if="phase !== 'done'" text size="small" :disabled="busy" @click="restart">重新開始</el-button>
        </p>
        <RcloneQuestion
          v-if="phase === 'question' && step.question"
          :question="step.question"
          :error="step.error"
          :busy="busy"
          @answer="answer"
        />
        <template v-else-if="phase === 'login' && step.login_url">
          <el-alert v-if="step.error" class="bottom-gap" :title="step.error" type="error" :closable="false" show-icon />
          <RcloneLogin :login-url="step.login_url" :callback-url="step.callback_url ?? ''" :backend="step.backend" :busy="busy" @callback="callback" />
        </template>
        <template v-else-if="phase === 'done'">
          <el-alert type="success" :closable="false" show-icon title="rclone 的問題都回答完了。" />
          <dl class="wizard-summary small">
            <dt>名稱</dt>
            <dd>{{ step.name }}</dd>
            <dt>類型</dt>
            <dd>{{ step.backend }}</dd>
            <dt>設定項目</dt>
            <dd>{{ step.keys.length ? step.keys.join('、') : '（無）' }}</dd>
          </dl>
          <p class="muted small">設定值（token、密碼）不會顯示。</p>
          <p v-if="replaces(step.name)" class="small warning-text">將取代既有的 remote「{{ step.name }}」。</p>
          <el-button type="primary" :loading="busy" @click="finish">寫入 rclone.conf</el-button>
        </template>
      </template>

      <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    </div>
    <template #footer>
      <span class="muted small wizard-footnote">關閉視窗會保留進度（閒置 15 分鐘後結束）。</span>
      <el-button :disabled="busy" @click="cancel">取消精靈</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.wizard-full {
  width: 100%;
}
.bottom-gap {
  margin-bottom: 0.75rem;
}
.wizard-summary {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 0.25rem 1rem;
}
.wizard-summary dd {
  margin: 0;
}
.wizard-footnote {
  margin-right: 0.75rem;
}
</style>
