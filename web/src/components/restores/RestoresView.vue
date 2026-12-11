<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import { apiRequest } from '../../api/client'
import type { Dashboard, DestructiveRequest, DownloadedRestore, ManifestReview, RestoreList } from '../../api/types'
import {
  CLEAN_CONFIRM_WORD,
  destructiveArgv,
  restoreApplyRequest,
  restoreCleanRequest,
  restoreInstallManifestRequest,
  startDestructiveTask,
  type Confirmation,
} from '../../domain/destructive'
import { formatTime } from '../../domain/format'
import { groupRestores, loadManifestReview, loadRestores, restoreTarget } from '../../domain/restores'
import ConfirmDestructiveDialog from '../shared/ConfirmDestructiveDialog.vue'

const data = ref<RestoreList | null>(null)
const loading = ref(false)
const error = ref('')

const groups = computed(() => groupRestores(data.value?.restores ?? []))
// Services with a local backup.yaml (dashboard); null while unknown.
const localServices = ref<Set<string> | null>(null)

/** The service has no backup.yaml on this host (a fresh rebuild). */
function missingManifest(service: string): boolean {
  return localServices.value !== null && !localServices.value.has(service)
}

async function loadLocalServices(): Promise<void> {
  try {
    const dashboard = await apiRequest<Dashboard>('/api/dashboard', { poll: true })
    localServices.value = new Set(dashboard.services.map((s) => s.service))
  } catch {
    localServices.value = null
  }
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    ;[data.value] = await Promise.all([loadRestores(), loadLocalServices()])
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => void load())

// Reviewing a restore's _meta/backup.yaml before installing it.
const reviewOpen = ref(false)
const reviewing = ref<DownloadedRestore | null>(null)
const review = ref<ManifestReview | null>(null)
const reviewError = ref('')
const reviewLoading = ref(false)
const reviewed = ref(false)

async function openReview(r: DownloadedRestore): Promise<void> {
  reviewing.value = r
  review.value = null
  reviewError.value = ''
  reviewed.value = false
  reviewOpen.value = true
  reviewLoading.value = true
  try {
    review.value = await loadManifestReview(r)
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) reviewError.value = e instanceof Error ? e.message : String(e)
  } finally {
    reviewLoading.value = false
  }
}

const canInstall = computed(() => !!review.value && !review.value.problem && reviewed.value)

function openInstall(): void {
  const r = reviewing.value
  const m = review.value
  if (!r || !m || !canInstall.value) return
  reviewOpen.value = false
  pending.value = { action: 'install', restore: r, review: m }
  dialogOpen.value = true
}

// The open confirmation: applying one restore, installing its reviewed
// backup.yaml, or deleting one or all.
type Pending =
  | { action: 'apply'; restore: DownloadedRestore }
  | { action: 'install'; restore: DownloadedRestore; review: ManifestReview }
  | { action: 'clean'; restore: DownloadedRestore | null }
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
  if (p.action === 'install') return restoreInstallManifestRequest(p.restore.service, p.restore.id, p.review.sha256, c)
  return restoreCleanRequest(p.restore ? [restoreTarget(p.restore)] : null, c)
}

const dialog = computed(() => {
  const p = pending.value
  if (!p) return { title: '', description: '', word: CLEAN_CONFIRM_WORD, command: '', submitLabel: '' }
  const command = `backupctl ${destructiveArgv(requestFor(p, { confirm: '' }), p.restore?.path).join(' ')}`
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
  if (p.action === 'install') {
    const r = p.restore
    return {
      title: `安裝 ${r.service} 的 backup.yaml`,
      description:
        `把 ${r.id} 這份還原裡你剛審核的 backup.yaml 安裝到 ${p.review.target}。` +
        'backup.yaml 決定套用還原時會寫入哪些路徑與 volume、執行哪些 hook；如果檔案在審核後有變動，backupctl 會拒絕安裝。',
      word: r.service,
      command,
      submitLabel: '安裝 backup.yaml',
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
      全新主機還沒有服務的 backup.yaml 時，先按「審核 backup.yaml」檢查並安裝還原裡的那份，再套用。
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
      <h3 class="inline-row">
        {{ g.service }}
        <el-tag v-if="missingManifest(g.service)" type="warning" size="small">缺少 backup.yaml</el-tag>
      </h3>
      <p v-if="missingManifest(g.service)" class="muted small">
        這台主機還沒有 {{ g.service }} 的 backup.yaml，套用會被拒絕。先審核並安裝還原裡的 backup.yaml，再按「套用」。
      </p>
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
        <el-table-column label="" :width="localServices === null || missingManifest(g.service) ? 300 : 160">
          <template #default="{ row }">
            <el-button
              v-if="localServices === null || missingManifest(g.service)"
              size="small"
              :type="missingManifest(g.service) ? 'primary' : 'default'"
              @click="openReview(row)"
            >審核 backup.yaml</el-button>
            <el-button size="small" type="warning" @click="openApply(row)">套用</el-button>
            <el-button size="small" type="danger" plain @click="openClean(row)">刪除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <el-dialog
      v-model="reviewOpen"
      :title="reviewing ? `審核 ${reviewing.service} 的 backup.yaml` : '審核 backup.yaml'"
      width="720px"
      append-to-body
      class="manifest-review"
    >
      <div v-loading="reviewLoading">
        <el-alert v-if="reviewError" :title="reviewError" type="error" show-icon :closable="false" />
        <template v-if="review">
          <el-alert
            v-if="review.installed"
            :title="`這台主機已經有 ${review.service} 的 backup.yaml（${review.target}），不需要安裝，可以直接套用。`"
            type="info"
            show-icon
            :closable="false"
          />
          <el-alert
            v-else-if="review.problem"
            :title="`無法安裝：${review.problem}`"
            type="error"
            show-icon
            :closable="false"
          />
          <p v-else class="muted small">
            這是快照裡的 <code>_meta/backup.yaml</code>。請確認服務、路徑、volume 與 hook 都正確，
            安裝後它會成為這台主機的 backup.yaml，之後的套用與備份都依它執行。
          </p>
          <dl class="manifest-review__facts">
            <dt>安裝位置</dt>
            <dd><code>{{ review.target }}</code></dd>
            <dt>SHA-256</dt>
            <dd><code>{{ review.sha256 }}</code></dd>
          </dl>
          <pre class="manifest-review__content" aria-label="backup.yaml 內容">{{ review.content }}</pre>
          <el-checkbox v-if="!review.problem" v-model="reviewed">我已檢查這份 backup.yaml 的內容</el-checkbox>
        </template>
      </div>
      <template #footer>
        <el-button @click="reviewOpen = false">取消</el-button>
        <el-button v-if="review && !review.problem" type="primary" :disabled="!canInstall" @click="openInstall">
          安裝 backup.yaml
        </el-button>
      </template>
    </el-dialog>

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

<style scoped>
.manifest-review__facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 4px 12px;
  margin: 12px 0;
}
.manifest-review__facts dd {
  margin: 0;
  word-break: break-all;
}
.manifest-review__content {
  max-height: 360px;
  overflow: auto;
  padding: 12px;
  margin: 0 0 12px;
  border: 1px solid var(--el-border-color);
  border-radius: 4px;
  background: var(--el-fill-color-light);
  font-size: 12px;
  white-space: pre;
}
</style>
