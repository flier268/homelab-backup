<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import type { Notifications } from '../../api/types'
import { routeHash } from '../../composables/useHashNavigation'
import { loadNotifications } from '../../domain/notifications'
import FixHint from '../shared/FixHint.vue'
import WebhookCard from './WebhookCard.vue'

const data = ref<Notifications | null>(null)
const error = ref('')
const loading = ref(false)

async function load(): Promise<void> {
  loading.value = true
  try {
    data.value = await loadNotifications()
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
  <main class="storage-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Notifications</p>
        <h2>事件通知</h2>
      </div>
      <el-button :loading="loading" @click="load">重新整理</el-button>
    </div>
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <template v-if="data">
      <el-alert
        v-if="data.config_error"
        type="error"
        :closable="false"
        show-icon
        :title="`無法讀取全域設定：${data.config_error}`"
      >
        <FixHint :remediation="data.config_fix">
          <a :href="routeHash('editor', 'global')">用設定編輯器修正</a>
        </FixHint>
      </el-alert>
      <template v-else>
        <section class="panel">
          <p class="muted small">
            備份、維護、檢查、狀態檢查與 systemd 單元失敗時，backupctl 會依每個 webhook 的「最低等級」與「事件」篩選後送出通知。
            webhook 的名稱、類型與篩選條件在 <a :href="routeHash('editor', 'global')">設定編輯器 → 全域設定 → 告警與通知</a> 編輯；
            網址是祕密，只能在這裡寫入，寫入後無法讀回。
          </p>
          <p class="muted small">
            同一次失敗可能產生多個事件：例如排程備份失敗會送出 <code>backup.failed</code>，接著 systemd 單元失敗再送出
            <code>unit.failed</code>。不想重複收到時，可用事件清單只保留其中一種。
          </p>
        </section>
        <section v-if="!data.webhooks.length" class="panel">
          <p class="muted">
            尚未設定 webhook。到 <a :href="routeHash('editor', 'global')">設定編輯器</a> 新增後儲存 config.yaml，再回到這裡寫入網址。
          </p>
        </section>
        <WebhookCard v-for="hook in data.webhooks" :key="hook.name" :webhook="hook" @changed="load" />
      </template>
    </template>
  </main>
</template>
