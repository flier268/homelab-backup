<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { Dashboard, Snapshot, SnapshotList, TaskKind, TaskRequest } from '../../api/types'
import { formatTime } from '../../domain/format'
import { TASK_KINDS, startTask, taskArgv } from '../../domain/tasks'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const form = reactive<{ kind: TaskKind; services: string[]; service: string; snapshot: string; dryRun: boolean }>({
  kind: 'backup',
  services: [],
  service: '',
  snapshot: 'latest',
  dryRun: false,
})
const serviceNames = ref<string[]>([])
const snapshots = ref<Snapshot[]>([])
const snapshotsLoading = ref(false)
const snapshotsError = ref('')
const error = ref('')
const submitting = ref(false)

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const request = computed<TaskRequest>(() => {
  switch (form.kind) {
    case 'backup':
      return { kind: 'backup', services: form.services }
    case 'restore':
      return { kind: 'restore', services: form.service ? [form.service] : [], snapshot: form.snapshot }
    case 'repo-maintain':
      return { kind: 'repo-maintain', dry_run: form.dryRun }
    default:
      return { kind: form.kind }
  }
})
const preview = computed(() => `backupctl ${taskArgv(request.value).join(' ')}`)
const hint = computed(() => TASK_KINDS.find((k) => k.kind === form.kind)?.hint ?? '')
const canSubmit = computed(() => form.kind !== 'restore' || form.service !== '')

async function loadServices(): Promise<void> {
  try {
    const dashboard = await apiRequest<Dashboard>('/api/dashboard', { poll: true })
    serviceNames.value = dashboard.services.filter((s) => s.enabled).map((s) => s.service).sort()
  } catch {
    // backup without a selection still works
  }
}

async function loadSnapshots(): Promise<void> {
  snapshots.value = []
  snapshotsError.value = ''
  if (!form.service) return
  snapshotsLoading.value = true
  try {
    const list = await apiRequest<SnapshotList>(`/api/snapshots?service=${encodeURIComponent(form.service)}`)
    snapshots.value = list.snapshots
  } catch (e) {
    snapshotsError.value = e instanceof Error ? e.message : String(e)
  } finally {
    snapshotsLoading.value = false
  }
}

watch(visible, (open) => {
  if (open) {
    error.value = ''
    void loadServices()
  }
}, { immediate: true })
watch(() => form.service, () => {
  form.snapshot = 'latest'
  if (form.kind === 'restore') void loadSnapshots()
})
watch(() => form.kind, (kind) => {
  if (kind === 'restore' && form.service && snapshots.value.length === 0) void loadSnapshots()
})

async function submit(): Promise<void> {
  if (!canSubmit.value) return
  submitting.value = true
  error.value = ''
  try {
    await startTask(request.value)
    visible.value = false
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="新增任務" width="560px" append-to-body>
    <el-form label-position="top" @submit.prevent>
      <el-form-item label="任務">
        <el-select v-model="form.kind" aria-label="任務種類" style="width: 100%">
          <el-option v-for="k in TASK_KINDS" :key="k.kind" :label="k.label" :value="k.kind" />
        </el-select>
        <p class="muted small">{{ hint }}</p>
      </el-form-item>

      <el-form-item v-if="form.kind === 'backup'" label="服務（不選則全部已啟用服務）">
        <el-select v-model="form.services" multiple clearable placeholder="全部已啟用服務" aria-label="服務" style="width: 100%">
          <el-option v-for="name in serviceNames" :key="name" :label="name" :value="name" />
        </el-select>
      </el-form-item>

      <template v-if="form.kind === 'restore'">
        <el-form-item label="服務" required>
          <el-select v-model="form.service" placeholder="選擇服務" aria-label="還原服務" style="width: 100%">
            <el-option v-for="name in serviceNames" :key="name" :label="name" :value="name" />
          </el-select>
        </el-form-item>
        <el-form-item label="快照">
          <el-select v-model="form.snapshot" :loading="snapshotsLoading" :disabled="!form.service" aria-label="快照" style="width: 100%">
            <el-option label="最新 (latest)" value="latest" />
            <el-option
              v-for="s in snapshots"
              :key="s.id"
              :label="`${formatTime(s.time)}  ${s.short_id}`"
              :value="s.short_id || s.id"
            />
          </el-select>
          <p v-if="snapshotsError" class="error-text small">{{ snapshotsError }}</p>
        </el-form-item>
        <el-alert title="只下載到 restore_root，不會覆寫服務資料" type="info" show-icon :closable="false" />
      </template>

      <el-form-item v-if="form.kind === 'repo-maintain'">
        <el-checkbox v-model="form.dryRun">僅預覽（--dry-run）</el-checkbox>
      </el-form-item>

      <el-form-item label="將執行">
        <code class="task-preview">{{ preview }}</code>
      </el-form-item>
      <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    </el-form>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :loading="submitting" :disabled="!canSubmit" @click="submit">開始</el-button>
    </template>
  </el-dialog>
</template>
