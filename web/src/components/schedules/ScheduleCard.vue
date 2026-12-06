<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { CronPreview, ManifestFile, ScheduleEdit } from '../../api/types'
import { classifySaveError, formatLockHolder, loadFile, type SaveFailure } from '../../domain/files'
import { formatTime } from '../../domain/format'
import {
  debounce,
  previewCron,
  sameSchedule,
  saveSchedule,
  scheduleOf,
  scheduleProblems,
} from '../../domain/schedules'

const props = defineProps<{ manifest: ManifestFile }>()

const loaded = ref<ScheduleEdit | null>(null)
const etag = ref('')
const form = reactive<ScheduleEdit>({ cron: '', enabled: true, retry_after: '', max_lateness: '' })
const loadError = ref('')
const preview = ref<CronPreview | null>(null)
const previewError = ref('')
const saving = ref(false)
const failure = ref<SaveFailure | null>(null)

const problems = computed(() => scheduleProblems(form))
const changed = computed(() => loaded.value !== null && !sameSchedule(loaded.value, form))

async function load(): Promise<void> {
  try {
    const doc = await loadFile({ kind: 'service', dir: props.manifest.dir })
    const schedule = scheduleOf(doc.content)
    loaded.value = { ...schedule }
    Object.assign(form, schedule)
    etag.value = doc.etag
    loadError.value = ''
    failure.value = null
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) loadError.value = e instanceof Error ? e.message : String(e)
  }
}

const updatePreview = debounce(async (cron: string) => {
  if (!cron.trim()) {
    preview.value = null
    previewError.value = ''
    return
  }
  try {
    preview.value = await previewCron(cron)
    previewError.value = ''
  } catch (e) {
    preview.value = null
    if (e instanceof ApiError && e.status === 422) previewError.value = e.problems[0] ?? e.message
    else if (!(e instanceof ApiError && e.status === 401)) previewError.value = e instanceof Error ? e.message : String(e)
  }
}, 400)

watch(() => form.cron, (cron) => updatePreview(cron))
onMounted(load)
onBeforeUnmount(() => updatePreview.cancel())

async function save(): Promise<void> {
  saving.value = true
  failure.value = null
  try {
    const doc = await saveSchedule(props.manifest.dir, { ...form }, etag.value)
    etag.value = doc.etag
    loaded.value = { ...form }
    ElMessage.success(`已更新 ${props.manifest.service ?? props.manifest.dir} 的排程`)
  } catch (e) {
    failure.value = classifySaveError(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="panel schedule-card">
    <div class="section-heading">
      <div>
        <p class="eyebrow">{{ manifest.dir }}/backup.yaml</p>
        <h3>{{ manifest.service ?? manifest.dir }}</h3>
      </div>
      <el-switch v-model="form.enabled" active-text="排程啟用" :disabled="!loaded" />
    </div>
    <el-alert v-if="loadError" :title="loadError" type="error" :closable="false" show-icon />
    <el-form v-else label-position="top" class="schedule-form">
      <el-form-item label="cron（分 時 日 月 星期，伺服器時區）">
        <el-input v-model="form.cron" placeholder="30 3 * * *" />
      </el-form-item>
      <div class="inline-row">
        <el-form-item label="失敗後重試間隔 retry_after">
          <el-input v-model="form.retry_after" placeholder="30m（預設）" />
        </el-form-item>
        <el-form-item label="最多延遲 max_lateness">
          <el-input v-model="form.max_lateness" placeholder="不限" />
        </el-form-item>
      </div>
    </el-form>
    <div v-if="preview" class="muted small">
      接下來 5 次（伺服器時間 {{ preview.timezone }}）：
      <template v-if="preview.next_local?.length">
        <span v-for="at in preview.next_local" :key="at" class="schedule-run">{{ at }}</span>
      </template>
      <span v-for="at in preview.next" v-else :key="at" class="schedule-run">{{ formatTime(at) }}</span>
      <span v-if="!preview.next.length">這個 cron 不會在任何真實日期執行</span>
    </div>
    <p v-if="previewError" class="error-text small">{{ previewError }}</p>
    <ul v-if="problems.length" class="problem-list">
      <li v-for="p in problems" :key="p">{{ p }}</li>
    </ul>
    <el-alert
      v-if="failure && failure.kind !== 'signed-out'"
      class="top-gap"
      type="error"
      :closable="false"
      show-icon
      :title="failure.kind === 'stale' ? '檔案在載入後被修改過，請重新載入後再改。' : failure.kind === 'locked' ? `備份或維護正在執行${formatLockHolder(failure.lock)}，請稍後再儲存。` : failure.message"
    >
      <ul v-if="failure.kind === 'invalid'" class="problem-list">
        <li v-for="p in failure.problems" :key="p">{{ p }}</li>
      </ul>
    </el-alert>
    <div class="button-row top-gap">
      <el-button
        type="primary"
        :disabled="!changed || problems.length > 0"
        :loading="saving"
        @click="save"
      >
        儲存排程
      </el-button>
      <el-button :disabled="!changed && !failure" @click="load">重新載入</el-button>
      <slot name="actions" />
      <span class="muted small">只改寫 schedule 區塊，檔案其他內容（包含註解）保持不變。</span>
    </div>
  </section>
</template>
