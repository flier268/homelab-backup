<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { AuditEntry, AuditList } from '../../api/types'
import { formatTime } from '../../domain/format'

const entries = ref<AuditEntry[]>([])
const loading = ref(false)
const error = ref('')

const actionLabels: Record<string, string> = {
  login: '登入',
  'login.failed': '登入失敗',
  logout: '登出',
  'task.start': '啟動任務',
  'task.start-failed': '任務啟動失敗',
  'task.cancel': '取消任務',
  'task.cancel-failed': '取消任務失敗',
  'timer.enable': '啟用排程',
  'timer.disable': '停用排程',
  'timer.enable-failed': '啟用排程失敗',
  'timer.disable-failed': '停用排程失敗',
}

function actionLabel(action: string): string {
  return actionLabels[action] ?? action
}

function isFailure(action: string): boolean {
  return action.endsWith('failed')
}

async function load(): Promise<void> {
  loading.value = true
  try {
    entries.value = (await apiRequest<AuditList>('/api/audit?limit=200')).entries
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => void load())
</script>

<template>
  <main class="audit-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Audit</p>
        <h2>稽核紀錄</h2>
      </div>
      <el-button :loading="loading" @click="load">重新整理</el-button>
    </div>
    <p class="muted small">最近 200 筆登入、任務與排程變更（/var/lib/homelab-backup/web/audit.log）。</p>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <section class="panel">
      <el-table :data="entries" empty-text="沒有紀錄">
        <el-table-column label="時間" min-width="150">
          <template #default="{ row }">{{ formatTime(row.time) }}</template>
        </el-table-column>
        <el-table-column label="來源" prop="client" min-width="130" />
        <el-table-column label="動作" min-width="130">
          <template #default="{ row }">
            <el-tag :type="isFailure(row.action) ? 'danger' : 'info'">{{ actionLabel(row.action) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="內容" min-width="300">
          <template #default="{ row }"><code v-if="row.detail">{{ row.detail }}</code></template>
        </el-table-column>
      </el-table>
    </section>
  </main>
</template>
