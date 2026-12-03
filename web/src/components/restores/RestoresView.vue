<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import type { DestructiveRequest, DownloadedRestore, RestoreList } from '../../api/types'
import {
  CLEAN_CONFIRM_WORD,
  destructiveArgv,
  restoreApplyRequest,
  restoreCleanRequest,
  startDestructiveTask,
  type Confirmation,
} from '../../domain/destructive'
import { formatTime } from '../../domain/format'
import { groupRestores, loadRestores, restoreTarget } from '../../domain/restores'
import ConfirmDestructiveDialog from '../shared/ConfirmDestructiveDialog.vue'

const data = ref<RestoreList | null>(null)
const loading = ref(false)
const error = ref('')

const groups = computed(() => groupRestores(data.value?.restores ?? []))

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    data.value = await loadRestores()
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => void load())

// The open confirmation: applying one restore, or deleting one or all.
type Pending = { action: 'apply'; restore: DownloadedRestore } | { action: 'clean'; restore: DownloadedRestore | null }
const pending = ref<Pending | null>(null)
const dialogOpen = ref(false)
const start = ref(false)

function openApply(r: DownloadedRestore): void {
  pending.value = { action: 'apply', restore: r }
  start.value = false
  dialogOpen.value = true
}

function openClean(r: DownloadedRestore | null): void {
  pending.value = { action: 'clean', restore: r }
  dialogOpen.value = true
}

function requestFor(p: Pending, c: Confirmation): DestructiveRequest {
  if (p.action === 'apply') return restoreApplyRequest(p.restore.service, p.restore.id, start.value, c)
  return restoreCleanRequest(p.restore ? [restoreTarget(p.restore)] : null, c)
}

const dialog = computed(() => {
  const p = pending.value
  if (!p) return { title: '', description: '', word: CLEAN_CONFIRM_WORD, command: '', submitLabel: '' }
  const command = `backupctl ${destructiveArgv(requestFor(p, { confirm: '', adminPassword: '' }), p.restore?.path).join(' ')}`
  if (p.action === 'apply') {
    const r = p.restore
    return {
      title: `套用還原到 ${r.service}`,
      description:
        `以 ${r.id} 這份下載的還原取代 ${r.service} 目前的服務資料，原有資料會被覆寫。` +
        '套用時會先停止正在執行的容器，完成後重新啟動原本在執行的容器（與 backupctl restore apply 相同）。',
      word: r.service,
      command,
      submitLabel: '套用還原',
    }
  }
  return {
    title: p.restore ? '刪除下載的還原' : '刪除全部下載的還原',
    description: p.restore
      ? `永久刪除 ${p.restore.path}。刪除後無法復原，但 repository 裡的快照不受影響。`
      : `永久刪除 ${data.value?.restore_root ?? 'restore_root'} 下所有下載的還原。刪除後無法復原，但 repository 裡的快照不受影響。`,
    word: CLEAN_CONFIRM_WORD,
    command,
    submitLabel: '刪除',
  }
})

async function submit(c: Confirmation): Promise<void> {
  if (!pending.value) return
  await startDestructiveTask(requestFor(pending.value, c))
}
</script>

<template>
  <main class="restores-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Restores</p>
        <h2>還原</h2>
      </div>
      <div class="inline-row">
        <el-button :loading="loading" @click="load">重新整理</el-button>
        <el-button type="danger" plain :disabled="!data?.restores.length" @click="openClean(null)">全部刪除</el-button>
      </div>
    </div>
    <p class="muted small">
      下載到 <code>{{ data?.restore_root ?? 'restore_root' }}</code> 的還原。套用會以該份還原取代服務資料；刪除只移除下載的檔案。
    </p>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />

    <section v-if="data && !groups.length" class="panel">
      <el-empty description="目前沒有下載的還原">
        <p class="muted small">
          在「快照」頁按快照的「下載還原」，backupctl 會把快照下載到
          <code>{{ data.restore_root }}</code>，之後就能在這裡套用或刪除。
        </p>
        <a href="#/snapshots">前往快照</a>
      </el-empty>
    </section>

    <section v-for="g in groups" :key="g.service" v-loading="loading" class="panel">
      <h3>{{ g.service }}</h3>
      <el-table :data="g.restores" row-key="id">
        <el-table-column label="下載時間" min-width="160">
          <template #default="{ row }">{{ formatTime(row.created_at) }}</template>
        </el-table-column>
        <el-table-column label="ID" min-width="220">
          <template #default="{ row }"><code>{{ row.id }}</code></template>
        </el-table-column>
        <el-table-column label="位置" min-width="260">
          <template #default="{ row }"><code>{{ row.path }}</code></template>
        </el-table-column>
        <el-table-column label="" width="160">
          <template #default="{ row }">
            <el-button size="small" type="warning" @click="openApply(row)">套用</el-button>
            <el-button size="small" type="danger" plain @click="openClean(row)">刪除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <ConfirmDestructiveDialog
      v-model="dialogOpen"
      :title="dialog.title"
      :description="dialog.description"
      :word="dialog.word"
      :command="dialog.command"
      :submit-label="dialog.submitLabel"
      :submit="submit"
    >
      <template v-if="pending?.action === 'apply'">
        <el-checkbox v-model="start">套用後啟動 Compose stack</el-checkbox>
        <p class="muted small">
          勾選時完成後執行 <code>docker compose up -d</code> 啟動整個 stack（--start；files 模式的服務不支援）。
        </p>
      </template>
    </ConfirmDestructiveDialog>
  </main>
</template>
