<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { Dashboard, Snapshot, SnapshotList } from '../../api/types'
import { destructiveArgv, snapshotDeleteRequest, startDestructiveTask, type Confirmation } from '../../domain/destructive'
import { formatTime } from '../../domain/format'
import { startTask } from '../../domain/tasks'
import ConfirmDestructiveDialog from '../shared/ConfirmDestructiveDialog.vue'

const services = ref<string[]>([])
const service = ref('')
const snapshots = ref<Snapshot[]>([])
const loaded = ref(false)
const loading = ref(false)
const error = ref('')

async function loadServices(): Promise<void> {
  try {
    const dashboard = await apiRequest<Dashboard>('/api/dashboard', { poll: true })
    services.value = dashboard.services.map((s) => s.service).sort()
  } catch {
    // the list still works without the filter choices
  }
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const query = service.value ? `?service=${encodeURIComponent(service.value)}` : ''
    const result = await apiRequest<SnapshotList>(`/api/snapshots${query}`)
    // The server sorts newest first by instant (offsets may differ).
    snapshots.value = result.snapshots
    loaded.value = true
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      error.value = '已有快照查詢在執行，請稍候'
    } else if (!(e instanceof ApiError && e.status === 401)) {
      error.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    loading.value = false
  }
}

async function restore(row: Snapshot): Promise<void> {
  if (!row.service) return
  try {
    await ElMessageBox.confirm(
      `將 ${row.service} 的快照 ${row.short_id}（${formatTime(row.time)}）下載到 restore_root。只下載，不會覆寫服務資料。`,
      '下載還原',
      { confirmButtonText: '下載', cancelButtonText: '取消', type: 'info' },
    )
  } catch {
    return
  }
  try {
    await startTask({ kind: 'restore', services: [row.service], snapshot: row.short_id || row.id })
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) ElMessage.error(e instanceof Error ? e.message : String(e))
  }
}

// The snapshot being deleted (only snapshots with a service tag).
const deleting = ref<(Snapshot & { service: string }) | null>(null)
const deleteOpen = ref(false)
const prune = ref(false)

function openDelete(row: Snapshot): void {
  if (!row.service) return
  deleting.value = { ...row, service: row.service }
  prune.value = false
  deleteOpen.value = true
}

const deleteCommand = computed(() => {
  const s = deleting.value
  if (!s) return ''
  return `backupctl ${destructiveArgv(snapshotDeleteRequest(s.service, s.id, prune.value, { confirm: '', adminPassword: '' })).join(' ')}`
})

async function deleteSnapshot(c: Confirmation): Promise<void> {
  const s = deleting.value
  if (!s) return
  await startDestructiveTask(snapshotDeleteRequest(s.service, s.id, prune.value, c))
}

onMounted(() => {
  void loadServices()
  void load()
})
</script>

<template>
  <main class="snapshots-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Snapshots</p>
        <h2>快照</h2>
      </div>
      <div class="inline-row">
        <el-select v-model="service" placeholder="全部服務" style="width: 220px" aria-label="服務" @change="load">
          <el-option label="全部服務" value="" />
          <el-option v-for="name in services" :key="name" :label="name" :value="name" />
        </el-select>
        <el-button :loading="loading" @click="load">重新整理</el-button>
      </div>
    </div>
    <p class="muted small">
      直接查詢 restic repository（不取得全域鎖，備份進行中也能瀏覽）；遠端 repository 可能需要數十秒。
    </p>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <section class="panel">
      <el-table v-loading="loading" :data="snapshots" row-key="id" :empty-text="loaded ? '沒有快照' : '載入中'">
        <el-table-column label="時間" min-width="160">
          <template #default="{ row }">{{ formatTime(row.time) }}</template>
        </el-table-column>
        <el-table-column label="服務" min-width="140">
          <template #default="{ row }">{{ row.service ?? '—' }}</template>
        </el-table-column>
        <el-table-column label="ID" width="110">
          <template #default="{ row }"><code>{{ row.short_id }}</code></template>
        </el-table-column>
        <el-table-column label="路徑" min-width="240">
          <template #default="{ row }">
            <div v-for="p in row.paths" :key="p"><code>{{ p }}</code></div>
          </template>
        </el-table-column>
        <el-table-column label="標籤" min-width="200">
          <template #default="{ row }">
            <el-tag v-for="t in row.tags" :key="t" size="small" type="info" class="snapshot-tag">{{ t }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="" width="170">
          <template #default="{ row }">
            <template v-if="row.service">
              <el-button size="small" @click="restore(row)">下載還原</el-button>
              <el-button size="small" type="danger" plain @click="openDelete(row)">刪除</el-button>
            </template>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <ConfirmDestructiveDialog
      v-model="deleteOpen"
      :title="`刪除 ${deleting?.service ?? ''} 的快照`"
      :description="`從 repository 永久移除 ${deleting?.service ?? ''} 的快照 ${deleting?.short_id ?? ''}（${formatTime(deleting?.time)}）。刪除後無法復原，也無法再從這份快照還原。`"
      :word="deleting?.service ?? ''"
      :command="deleteCommand"
      submit-label="刪除快照"
      :submit="deleteSnapshot"
    >
      <el-checkbox v-model="prune">立即回收空間（prune）</el-checkbox>
      <p class="muted small">
        不勾選時只移除快照紀錄，空間在下次 repository 維護時回收；prune 需要較長時間並取得 repository 的獨佔鎖。
      </p>
    </ConfirmDestructiveDialog>
  </main>
</template>
