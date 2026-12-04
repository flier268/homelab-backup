<script setup lang="ts">
import ManifestFix from '../shared/ManifestFix.vue'
import { computed, onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { Dashboard, ManifestFile } from '../../api/types'
import { listManifests } from '../../domain/files'
import { useBackupNow } from '../../composables/useBackupNow'
import { routeHash } from '../../composables/useHashNavigation'
import ScheduleCard from './ScheduleCard.vue'

const manifests = ref<ManifestFile[]>([])
const dashboard = ref<Dashboard | null>(null)
const error = ref('')
const loading = ref(false)
const { starting, backupNow } = useBackupNow()

const editable = computed(() => manifests.value.filter((m) => m.exists && !m.error))
const broken = computed(() => manifests.value.filter((m) => m.exists && m.error))
const disabledServices = computed(() => new Set(dashboard.value?.services.filter((s) => !s.enabled).map((s) => s.service)))
const backupTimer = computed(() => dashboard.value?.units.find((u) => u.unit === 'homelab-backup.timer'))

async function load(): Promise<void> {
  loading.value = true
  try {
    const [list, dash] = await Promise.all([
      listManifests(),
      apiRequest<Dashboard>('/api/dashboard', { poll: true }).catch(() => null),
    ])
    manifests.value = list.manifests
    dashboard.value = dash
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="schedules-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Schedules</p>
        <h2>排程</h2>
      </div>
      <el-button :loading="loading" @click="load">重新整理</el-button>
    </div>

    <el-alert
      v-if="backupTimer && backupTimer.unit_file_state !== 'enabled'"
      type="warning"
      :closable="false"
      show-icon
      title="備份排程計時器（homelab-backup.timer）目前停用：下面的服務排程都不會自動執行。"
    >
      <a :href="routeHash('dashboard')">到儀表板啟用計時器</a>
    </el-alert>
    <p v-else class="muted small">
      每個服務依自己的 cron 執行；homelab-backup.timer 每隔幾分鐘檢查哪些服務到期。
      計時器（備份、檢查、維護、狀態通知）的開關在 <a :href="routeHash('dashboard')">儀表板</a>。
    </p>

    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <el-alert
      v-for="m in broken"
      :key="m.path"
      class="page-alert"
      type="error"
      :closable="false"
      show-icon
      :title="`${m.path}：${m.error}`"
    >
      <ManifestFix :remediation="m">
        <a :href="routeHash('editor', 'overview')">用設定編輯器修正</a>
      </ManifestFix>
    </el-alert>
    <p v-if="!loading && !error && !editable.length && !broken.length" class="muted">
      還沒有任何服務的 backup.yaml。到 <a :href="routeHash('editor', 'overview')">設定編輯器</a> 建立第一個服務。
    </p>
    <div class="schedule-grid">
      <ScheduleCard v-for="m in editable" :key="m.path" :manifest="m">
        <template #actions>
          <el-button
            v-if="m.service"
            :disabled="!!starting || disabledServices.has(m.service)"
            :loading="starting === m.service"
            @click="backupNow(m.service)"
          >
            立即執行
          </el-button>
        </template>
      </ScheduleCard>
    </div>
  </main>
</template>
