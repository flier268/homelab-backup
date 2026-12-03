<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { TaskInfo, TaskLogChunk } from '../../api/types'
import { formatSpan, formatTime } from '../../domain/format'
import { elapsedSeconds, isActive, kindLabel, statusTag } from '../../domain/tasks'
import { routeHash } from '../../composables/useHashNavigation'

const props = withDefaults(defineProps<{ id: string; pollMs?: number }>(), { pollMs: 1_000 })

const task = ref<TaskInfo | null>(null)
const log = ref('')
const error = ref('')
const cancelling = ref(false)
const pre = ref<HTMLElement | null>(null)
let offset = 0
let done = false
let timer: number | undefined
let stopped = false

const active = computed(() => task.value !== null && isActive(task.value.status))

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

async function loadTask(): Promise<void> {
  task.value = await apiRequest<TaskInfo>(`/api/tasks/${encodeURIComponent(props.id)}`, { poll: true })
}

/** Reads the log until it catches up with its size, then refreshes the task when it ended. */
async function poll(): Promise<void> {
  try {
    for (;;) {
      const chunk = await apiRequest<TaskLogChunk>(
        `/api/tasks/${encodeURIComponent(props.id)}/log?offset=${offset}`,
        { poll: true },
      )
      if (stopped) return
      if (chunk.data) await append(chunk.data)
      offset = chunk.offset
      done = chunk.done
      if (task.value && task.value.status !== chunk.status) await loadTask()
      if (chunk.offset >= chunk.size || chunk.data === '') break
    }
    error.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  }
  if (!done && !stopped && props.pollMs > 0) timer = window.setTimeout(() => void poll(), props.pollMs)
}

async function append(data: string): Promise<void> {
  const el = pre.value
  const atBottom = !el || el.scrollHeight - el.scrollTop - el.clientHeight < 24
  log.value += data
  if (atBottom) {
    await nextTick()
    if (pre.value) pre.value.scrollTop = pre.value.scrollHeight
  }
}

async function cancel(): Promise<void> {
  try {
    await ElMessageBox.confirm('送出 Ctrl-C（SIGINT）給這個任務？backupctl 會執行清理後結束。', '取消任務', {
      confirmButtonText: '取消任務',
      cancelButtonText: '返回',
      type: 'warning',
    })
  } catch {
    return
  }
  cancelling.value = true
  try {
    await apiRequest(`/api/tasks/${encodeURIComponent(props.id)}/cancel`, { method: 'POST' })
    await loadTask()
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) ElMessage.error(errorText(e))
  } finally {
    cancelling.value = false
  }
}

function reset(): void {
  window.clearTimeout(timer)
  task.value = null
  log.value = ''
  offset = 0
  done = false
}

async function start(): Promise<void> {
  reset()
  try {
    await loadTask()
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = errorText(e)
    return
  }
  await poll()
}

onMounted(() => void start())
watch(() => props.id, () => void start())
onBeforeUnmount(() => {
  stopped = true
  window.clearTimeout(timer)
})

const duration = computed(() => {
  const s = task.value ? elapsedSeconds(task.value.started_at, task.value.finished_at) : null
  return s === null ? '—' : formatSpan(s)
})
</script>

<template>
  <main class="task-detail-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow"><a :href="routeHash('tasks')">任務</a> / {{ id }}</p>
        <h2>{{ task ? kindLabel(task.kind) : '任務' }}</h2>
      </div>
      <el-button v-if="active" type="danger" :loading="cancelling" :disabled="task?.cancel_requested" @click="cancel">
        {{ task?.cancel_requested ? '取消中…' : '取消' }}
      </el-button>
    </div>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <section v-if="task" class="panel">
      <dl class="task-facts">
        <dt>指令</dt>
        <dd><code>backupctl {{ task.argv.join(' ') }}</code></dd>
        <dt>狀態</dt>
        <dd>
          <el-tag :type="statusTag(task.status).type">{{ statusTag(task.status).text }}</el-tag>
          <span v-if="task.exit_code !== null" class="muted small">結束碼 {{ task.exit_code }}</span>
        </dd>
        <dt>建立</dt>
        <dd>{{ formatTime(task.created_at) }}<span v-if="task.client" class="muted small">（{{ task.client }}）</span></dd>
        <dt>開始 / 結束</dt>
        <dd>{{ formatTime(task.started_at) }} → {{ formatTime(task.finished_at) }}（{{ duration }}）</dd>
      </dl>
      <p v-if="task.status === 'lost'" class="muted small">
        任務在沒有留下結果的情況下結束（例如網頁服務以子程序模式重新啟動，或主機重新開機）。
      </p>
    </section>
    <section class="panel">
      <h3>輸出</h3>
      <pre ref="pre" class="task-log" aria-label="任務輸出">{{ log || (active ? '等待輸出…' : '（沒有輸出）') }}</pre>
    </section>
  </main>
</template>
