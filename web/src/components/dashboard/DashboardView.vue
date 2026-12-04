<script setup lang="ts">
import ManifestFix from '../shared/ManifestFix.vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { Dashboard, ServiceStatus, UnitStatus } from '../../api/types'
import { formatAgo, formatSpan, formatTime } from '../../domain/format'
import { startTask } from '../../domain/tasks'
import UnitLogDialog from './UnitLogDialog.vue'

const props = withDefaults(defineProps<{ pollMs?: number }>(), { pollMs: 30_000 })

const data = ref<Dashboard | null>(null)
const error = ref('')
const loading = ref(false)
let timer: number | undefined

async function load(poll: boolean): Promise<void> {
  loading.value = true
  try {
    data.value = await apiRequest<Dashboard>('/api/dashboard', { poll })
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) {
      error.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void load(true)
  if (props.pollMs > 0) timer = window.setInterval(() => void load(true), props.pollMs)
})
onBeforeUnmount(() => window.clearInterval(timer))

const unitLabels: Record<string, string> = {
  'homelab-backup.timer': '備份排程',
  'homelab-backup-maintenance.timer': 'Repository 維護',
  'homelab-backup-check.timer': 'Repository 檢查',
  'homelab-backup-status.timer': '狀態通知',
  'homelab-backup-web.service': '網頁介面',
}

const backupTimer = computed(() => data.value?.units.find((u) => u.unit === 'homelab-backup.timer'))
const backupTimerOff = computed(
  () => backupTimer.value !== undefined && backupTimer.value.unit_file_state !== 'enabled',
)
const staleCount = computed(() => data.value?.services.filter((s) => s.stale).length ?? 0)
const failedCount = computed(
  () => data.value?.services.filter((s) => s.last_result === 'failed').length ?? 0,
)

function resultTag(s: ServiceStatus): { type: 'success' | 'danger' | 'warning' | 'info'; text: string } {
  switch (s.last_result) {
    case 'success':
      return { type: 'success', text: '成功' }
    case 'failed':
      return { type: 'danger', text: '失敗' }
    case 'running':
      return { type: 'warning', text: '執行中' }
    default:
      return { type: 'info', text: '無紀錄' }
  }
}

// Units whose enable/disable request is in flight.
const toggling = reactive<Record<string, boolean>>({})
const starting = ref('')

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

async function setTimer(u: UnitStatus, enabled: boolean): Promise<void> {
  toggling[u.unit] = true
  try {
    await apiRequest(`/api/timers/${encodeURIComponent(u.unit)}`, { method: 'POST', body: { enabled } })
    ElMessage.success(`${unitLabels[u.unit] ?? u.unit}已${enabled ? '啟用' : '停用'}`)
    await load(false)
  } catch (e) {
    // The switch follows unit_file_state, which did not change: it reverts.
    if (!(e instanceof ApiError && e.status === 401)) ElMessage.error(errorText(e))
  } finally {
    toggling[u.unit] = false
  }
}

async function backupNow(service?: string): Promise<void> {
  // A backup can stop services (consistency mode "stop"), so ask first.
  try {
    await ElMessageBox.confirm(
      service
        ? `現在備份 ${service}？依服務設定，備份期間可能會暫停該服務。`
        : '現在備份全部已啟用的服務？依服務設定，備份期間可能會暫停部分服務。',
      '立即備份',
      { confirmButtonText: '開始備份', cancelButtonText: '取消', type: 'warning' },
    )
  } catch {
    return
  }
  starting.value = service ?? '*'
  try {
    await startTask({ kind: 'backup', services: service ? [service] : [] })
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) ElMessage.error(errorText(e))
  } finally {
    starting.value = ''
  }
}

const logUnit = ref('')
const logOpen = ref(false)

function openLog(u: UnitStatus): void {
  logUnit.value = u.unit
  logOpen.value = true
}

function isTimer(u: UnitStatus): boolean {
  return u.unit.endsWith('.timer')
}

function unitActive(u: UnitStatus): boolean {
  return u.active_state === 'active'
}
</script>

<template>
  <main class="dashboard-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Dashboard</p>
        <h2>儀表板</h2>
      </div>
      <div class="inline-row">
        <el-button :loading="loading" @click="load(false)">重新整理</el-button>
        <el-button type="primary" :loading="starting === '*'" :disabled="!!starting" @click="backupNow()">
          立即備份全部
        </el-button>
      </div>
    </div>

    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />

    <template v-if="data">
      <el-alert
        v-if="data.config_error"
        title="無法讀取全域設定"
        type="error"
        show-icon
        :closable="false"
      >
        <p>{{ data.config_error }}</p>
        <a href="#/setup">開始首次設定</a>
      </el-alert>
      <el-alert
        v-if="backupTimerOff"
        title="備份排程未啟用"
        description="homelab-backup.timer 未啟用，服務不會自動備份。確認首次備份成功後，在下方「排程與服務單元」啟用它。"
        type="warning"
        show-icon
        :closable="false"
      />
      <el-alert
        v-for="m in data.manifest_errors"
        :key="m.path"
        :title="`無法載入 ${m.path}`"
        type="warning"
        show-icon
        :closable="false"
      >
        <p>{{ m.error }}</p>
        <ManifestFix :remediation="m" />
      </el-alert>

      <div class="dashboard-cards">
        <section class="panel dashboard-card">
          <h3>主機</h3>
          <dl>
            <dt>Host ID</dt>
            <dd>{{ data.host_id ?? '—' }}</dd>
            <dt>Repository</dt>
            <dd><code>{{ data.repository ?? '—' }}</code></dd>
            <dt>版本</dt>
            <dd>backupctl {{ data.version }}</dd>
          </dl>
        </section>
        <section class="panel dashboard-card">
          <h3>全域鎖</h3>
          <p v-if="data.lock_error" class="error-text">{{ data.lock_error }}</p>
          <p v-else-if="!data.lock"><el-tag type="success">閒置</el-tag></p>
          <p v-else>
            <el-tag type="warning">執行中</el-tag>
            PID {{ data.lock.pid || '—' }}，開始於 {{ formatTime(data.lock.started) }}
          </p>
        </section>
        <section class="panel dashboard-card">
          <h3>服務</h3>
          <p class="dashboard-count">{{ data.services.length }}</p>
          <p>
            <el-tag v-if="staleCount" type="danger">{{ staleCount }} 個逾期未成功</el-tag>
            <el-tag v-if="failedCount" type="danger">{{ failedCount }} 個上次失敗</el-tag>
            <el-tag v-if="!staleCount && !failedCount" type="success">全部正常</el-tag>
          </p>
        </section>
      </div>

      <section class="panel">
        <h3>服務狀態</h3>
        <el-table :data="data.services" empty-text="沒有服務（services_root 下沒有 backup.yaml）" row-key="service">
          <el-table-column label="服務" min-width="160">
            <template #default="{ row }">
              <strong>{{ row.name || row.service }}</strong>
              <div class="muted small">{{ row.service }}</div>
            </template>
          </el-table-column>
          <el-table-column label="排程" min-width="140">
            <template #default="{ row }">
              <code v-if="row.cron">{{ row.cron }}</code>
              <span v-else>—</span>
              <el-tag v-if="!row.enabled || !row.schedule_enabled" size="small" type="info">停用</el-tag>
            </template>
          </el-table-column>
          <el-table-column label="上次結果" width="110">
            <template #default="{ row }">
              <el-tag :type="resultTag(row).type">{{ resultTag(row).text }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column label="上次成功" min-width="170">
            <template #default="{ row }">
              <div>{{ formatTime(row.last_success_at) }}</div>
              <div v-if="row.last_success_at" class="muted small">{{ formatAgo(row.last_success_at, data.now) }}</div>
            </template>
          </el-table-column>
          <el-table-column label="下次執行" min-width="150">
            <template #default="{ row }">{{ formatTime(row.next_run_at) }}</template>
          </el-table-column>
          <el-table-column label="狀態" min-width="200">
            <template #default="{ row }">
              <el-tag v-if="row.stale" type="danger">逾期未成功</el-tag>
              <el-tag v-else-if="row.due" type="warning">待執行</el-tag>
              <span v-else class="muted small">{{ row.schedule_status }}</span>
              <div v-if="row.stale && row.max_success_age_seconds" class="muted small">
                超過 {{ formatSpan(row.max_success_age_seconds) }} 沒有成功備份
              </div>
              <div v-if="row.error" class="error-text small">{{ row.error }}</div>
              <div v-if="row.last_error" class="error-text small">{{ row.last_error }}</div>
              <div v-if="row.last_retention_error" class="error-text small">保留策略：{{ row.last_retention_error }}</div>
            </template>
          </el-table-column>
          <el-table-column label="" width="110">
            <template #default="{ row }">
              <el-button
                size="small"
                :disabled="!row.enabled || !!starting"
                :loading="starting === row.service"
                @click="backupNow(row.service)"
              >
                立即備份
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </section>

      <section class="panel">
        <h3>排程與服務單元</h3>
        <el-alert
          v-if="data.units_error"
          title="無法讀取計時器與服務單元的狀態"
          :description="data.units_error"
          type="warning"
          show-icon
          :closable="false"
        />
        <el-table v-else :data="data.units" row-key="unit">
          <el-table-column label="單元" min-width="220">
            <template #default="{ row }">
              <strong>{{ unitLabels[row.unit] ?? row.unit }}</strong>
              <div class="muted small"><code>{{ row.unit }}</code></div>
            </template>
          </el-table-column>
          <el-table-column label="啟用" width="130">
            <template #default="{ row }">
              <el-switch
                v-if="isTimer(row)"
                :model-value="row.unit_file_state === 'enabled'"
                :loading="toggling[row.unit]"
                :aria-label="`啟用 ${row.unit}`"
                @change="(value: string | number | boolean) => setTimer(row, Boolean(value))"
              />
              <el-tag v-else :type="row.unit_file_state === 'enabled' ? 'success' : 'info'">
                {{ row.unit_file_state === 'enabled' ? '已啟用' : row.unit_file_state || '—' }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column label="狀態" width="140">
            <template #default="{ row }">
              <el-tag :type="unitActive(row) ? 'success' : row.active_state === 'failed' ? 'danger' : 'info'">
                {{ row.active_state }}{{ row.sub_state ? ` (${row.sub_state})` : '' }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column label="上次觸發" min-width="180" prop="last_run" />
          <el-table-column label="下次觸發" min-width="180" prop="next_run" />
          <el-table-column label="" width="90">
            <template #default="{ row }">
              <el-button size="small" @click="openLog(row)">紀錄</el-button>
            </template>
          </el-table-column>
        </el-table>
      </section>
    </template>
    <UnitLogDialog v-model="logOpen" :unit="logUnit" :label="unitLabels[logUnit]" />
  </main>
</template>
