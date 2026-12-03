<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { TaskInfo, TaskOverview } from '../../api/types'
import { formatSpan, formatTime } from '../../domain/format'
import { elapsedSeconds, isActive, statusTag } from '../../domain/tasks'
import { routeHash } from '../../composables/useHashNavigation'
import TaskDialog from './TaskDialog.vue'

const props = withDefaults(defineProps<{ pollMs?: number }>(), { pollMs: 5_000 })

const overview = ref<TaskOverview | null>(null)
const error = ref('')
const loading = ref(false)
const dialogOpen = ref(false)
let timer: number | undefined

const anyActive = computed(() => overview.value?.tasks.some((t) => isActive(t.status)) ?? false)
const canStart = computed(() => overview.value !== null && !overview.value.unavailable)

async function load(poll: boolean): Promise<void> {
  loading.value = !poll
  try {
    overview.value = await apiRequest<TaskOverview>('/api/tasks', { poll })
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
  schedule()
}

function schedule(): void {
  window.clearTimeout(timer)
  if (props.pollMs > 0 && anyActive.value) timer = window.setTimeout(() => void load(true), props.pollMs)
}

function open(task: TaskInfo): void {
  window.location.hash = routeHash('tasks', task.id)
}

function openAudit(): void {
  window.location.hash = routeHash('audit')
}

function duration(task: TaskInfo): string {
  const s = elapsedSeconds(task.started_at, task.finished_at)
  return s === null ? '—' : formatSpan(s)
}

onMounted(() => void load(true))
onBeforeUnmount(() => window.clearTimeout(timer))
</script>

<template>
  <main class="tasks-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Tasks</p>
        <h2>任務</h2>
      </div>
      <div class="inline-row">
        <el-button link type="primary" @click="openAudit">稽核紀錄</el-button>
        <el-button :loading="loading" @click="load(false)">重新整理</el-button>
        <el-button type="primary" :disabled="!canStart" @click="dialogOpen = true">新增任務</el-button>
      </div>
    </div>

    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <template v-if="overview">
      <el-alert
        v-if="overview.unavailable"
        title="無法執行任務"
        :description="overview.unavailable"
        type="warning"
        show-icon
        :closable="false"
      />
      <el-alert
        v-else-if="overview.backend === 'child'"
        title="任務以子程序執行，重新啟動網頁服務會中斷執行中的任務"
        type="info"
        show-icon
        :closable="false"
      />
      <section class="panel">
        <el-table :data="overview.tasks" row-key="id" empty-text="尚無任務" class="clickable-rows" @row-click="open">
          <el-table-column label="建立時間" min-width="150">
            <template #default="{ row }">{{ formatTime(row.created_at) }}</template>
          </el-table-column>
          <el-table-column label="指令" min-width="260">
            <template #default="{ row }"><code>backupctl {{ row.argv.join(' ') }}</code></template>
          </el-table-column>
          <el-table-column label="狀態" width="120">
            <template #default="{ row }">
              <el-tag :type="statusTag(row.status).type">
                <span v-if="isActive(row.status)" class="task-spinner" aria-hidden="true" />
                {{ statusTag(row.status).text }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column label="結束碼" width="90">
            <template #default="{ row }">{{ row.exit_code ?? '—' }}</template>
          </el-table-column>
          <el-table-column label="耗時" width="110">
            <template #default="{ row }">{{ duration(row) }}</template>
          </el-table-column>
        </el-table>
      </section>
    </template>
    <TaskDialog v-model="dialogOpen" />
  </main>
</template>
