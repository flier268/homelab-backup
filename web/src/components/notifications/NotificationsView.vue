<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import type { Notifications } from '../../api/types'
import { routeHash } from '../../composables/useHashNavigation'
import { loadNotifications } from '../../domain/notifications'
import FixHint from '../shared/FixHint.vue'
import HealthchecksCard from './HealthchecksCard.vue'
import WebhookCard from './WebhookCard.vue'
import WebhookForm from './WebhookForm.vue'

const data = ref<Notifications | null>(null)
const error = ref('')
const loading = ref(false)
/** The open form: '' for a new webhook, the name of an edited one, or null. */
const editing = ref<string | null>(null)

function others(name: string) {
  return data.value?.webhooks.filter((h) => h.name !== name) ?? []
}

async function saved(): Promise<void> {
  editing.value = null
  await load()
}

async function load(): Promise<void> {
  loading.value = true
  try {
    data.value = await loadNotifications()
    // The edited webhook may have been renamed or removed elsewhere.
    if (editing.value && !data.value.webhooks.some((h) => h.name === editing.value)) {
      ElMessage.warning(`${editing.value} 已在別處改名或刪除，編輯中的表單已關閉。`)
      editing.value = null
    }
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
      <div class="button-row">
        <el-button :loading="loading" @click="load">重新整理</el-button>
        <el-button
          v-if="data && !data.config_error"
          type="primary"
          :disabled="editing !== null"
          @click="editing = ''"
        >
          新增通知
        </el-button>
      </div>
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
            備份、維護、檢查、狀態檢查與 systemd 單元失敗時，backupctl 會依每個通知的「通知時機」與「事件」篩選後送出。
            網址是祕密，寫入後無法讀回。
          </p>
          <p class="muted small">
            同一次失敗可能產生多個事件：例如排程備份失敗會送出 <code>backup.failed</code>，接著 systemd 單元失敗再送出
            <code>unit.failed</code>。不想重複收到時，可用事件清單只保留其中一種。
          </p>
        </section>
        <WebhookForm v-if="editing === ''" :others="data.webhooks" @saved="saved" @cancel="editing = null" />
        <section v-else-if="!data.webhooks.length" class="panel">
          <p class="muted">還沒有任何通知。按「新增通知」，貼上 webhook 網址並測試後即可儲存。</p>
        </section>
        <template v-for="hook in data.webhooks" :key="hook.name">
          <WebhookForm
            v-if="editing === hook.name"
            :webhook="hook"
            :others="others(hook.name)"
            @saved="saved"
            @cancel="editing = null"
          />
          <WebhookCard v-else :webhook="hook" @changed="load" @edit="editing = hook.name" />
        </template>
        <HealthchecksCard v-if="data.healthchecks" :status="data.healthchecks" @changed="load" />
      </template>
    </template>
  </main>
</template>
