<script setup lang="ts">
import { computed, watch } from 'vue'
import type { GlobalConfig } from '../../domain/types'
import { GLOBAL_PATH_DEFAULTS as D } from '../../domain/defaults'
import { routeHash } from '../../composables/useHashNavigation'
import { createWebhook, levelLabel, webhookTypeLabel } from '../../domain/notifications'
import WebhookEditor from './WebhookEditor.vue'

const model = defineModel<GlobalConfig>({ required: true })
/** server: the file on this host, whose notifications the notifications page manages. */
defineProps<{ server?: boolean }>()
// Also for a document that replaces this one (reload, merge).
watch(model, (config) => {
  config.rclone ??= {}
  config.check ??= {}
  config.alert ??= {}
  config.alert.webhooks ??= []
}, { immediate: true, flush: 'sync' })

const rclone = computed(() => model.value.rclone!)
const check = computed(() => model.value.check!)
const alert = computed(() => model.value.alert!)
const webhooks = computed(() => model.value.alert!.webhooks!)

function addWebhook(): void {
  webhooks.value.push(createWebhook(webhooks.value))
}

function removeWebhook(index: number): void {
  webhooks.value.splice(index, 1)
}
</script>

<template>
  <div class="editor-stack">
    <el-alert
      title="全域設定控制備份儲存庫與工作目錄；受保護的 backup.yaml 會授權其中宣告的確切 path 與 volume。"
      type="info"
      :closable="false"
      show-icon
    />

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">IDENTITY</p>
          <h2>主機與服務位置</h2>
        </div>
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="Host ID">
            <el-input v-model="model.host_id" placeholder="server-a" />
          </el-form-item>
          <el-form-item label="服務根目錄">
            <el-input v-model="model.services_root" :placeholder="`預設 ${D.services_root}`" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">STORAGE</p>
          <h2>備份目的地</h2>
        </div>
      </div>
      <el-form label-position="top">
        <el-form-item label="Repository">
          <el-input
            v-model="model.repository"
            placeholder="/mnt/backup/restic/server-a"
          />
          <div class="field-help">
            任何 restic repository：本機路徑、<code>sftp:user@host:/path</code>、
            <code>rest:https://host:8000/</code>、<code>s3:</code>、<code>b2:</code>，
            或 <code>rclone:remote:path</code>。
          </div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="Restic 密碼檔">
            <el-input v-model="model.password_file" :placeholder="`預設 ${D.password_file}`" />
          </el-form-item>
          <el-form-item label="Backend 憑證檔（選填）">
            <el-input
              v-model="model.repository_env_file"
              placeholder="s3／b2 等：/etc/homelab-backup/repository.env"
            />
          </el-form-item>
          <el-form-item label="rclone 設定檔（rclone: 才需要）">
            <el-input
              v-model="model.rclone_config"
              placeholder="/etc/homelab-backup/rclone/rclone.conf"
            />
          </el-form-item>
          <el-form-item label="rclone 頻寬限制">
            <el-input
              v-model="rclone.bwlimit"
              placeholder="例如 10M；空白表示不限制"
            />
          </el-form-item>
          <el-form-item label="Repository check 抽樣">
            <el-input v-model="check.read_data_subset" placeholder="5%" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">RUNTIME</p>
          <h2>執行時目錄</h2>
          <p class="field-help">留空表示使用預設值。</p>
        </div>
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="Staging root">
            <el-input v-model="model.staging_root" :placeholder="`預設 ${D.staging_root}`" />
          </el-form-item>
          <el-form-item label="Restore root">
            <el-input v-model="model.restore_root" :placeholder="`預設 ${D.restore_root}`" />
          </el-form-item>
          <el-form-item label="State root">
            <el-input v-model="model.state_root" :placeholder="`預設 ${D.state_root}`" />
          </el-form-item>
          <el-form-item label="Cache root">
            <el-input v-model="model.cache_root" :placeholder="`預設 ${D.cache_root}`" />
          </el-form-item>
          <el-form-item label="Lock file">
            <el-input v-model="model.lock_file" :placeholder="`預設 ${D.lock_file}`" />
          </el-form-item>
          <el-form-item label="Volume helper image">
            <el-input v-model="model.volume_helper_image" :placeholder="`預設 ${D.volume_helper_image}`" />
          </el-form-item>
          <el-form-item label="容器引擎指令">
            <el-input v-model="model.docker_command" placeholder="預設 docker" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">ALERTS</p>
          <h2>告警與通知</h2>
          <p class="field-help">
            <code>backupctl status</code> 用這些門檻判斷備份是否逾期；healthchecks 與 webhook 的網址都是祕密，
            只寫在權限 0600 的檔案裡，不放進 config.yaml。
          </p>
        </div>
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="最長成功間隔（max_success_age）">
            <el-input v-model="alert.max_success_age" placeholder="例如 36h；空白則依排程推算" />
          </el-form-item>
          <el-form-item label="全域鎖逾時（max_lock_age）">
            <el-input v-model="alert.max_lock_age" placeholder="預設 13h" />
          </el-form-item>
          <el-form-item v-if="!server" label="healthchecks ping URL 檔（選填）">
            <el-input v-model="alert.notify_url_file" placeholder="/etc/homelab-backup/notify-url" />
          </el-form-item>
        </div>
      </el-form>

      <div class="section-heading top-gap">
        <div>
          <h3>{{ server ? '通知' : 'Webhooks' }}</h3>
          <p v-if="server" class="field-help">
            在 <a :href="routeHash('notifications')">通知頁</a> 新增、測試與修改；這裡只列出目前的設定，儲存其他設定不會動到它們。
          </p>
          <p v-else class="field-help">
            可設定多個 webhook，各自依等級與事件篩選；沒有內建的服務可選「自訂格式」。網址要寫在伺服器上各自的 URL 檔。
          </p>
        </div>
        <el-button v-if="!server" @click="addWebhook">新增 webhook</el-button>
      </div>
      <p v-if="server" class="small">
        healthchecks：<template v-if="alert.notify_url_file">已設定（{{ alert.notify_url_file }}）</template>
        <span v-else class="muted">未設定</span>
      </p>
      <p v-if="!webhooks.length" class="muted small">尚未設定 webhook。</p>
      <ul v-else-if="server" class="small">
        <li v-for="hook in webhooks" :key="hook.name">
          <strong>{{ hook.name }}</strong>（{{ webhookTypeLabel(hook.type) }}，{{ levelLabel(hook.min_level ?? 'warning') }}{{ hook.enabled === false ? '，已停用' : '' }}）
        </li>
      </ul>
      <template v-else>
        <WebhookEditor
          v-for="(hook, index) in webhooks"
          :key="index"
          v-model="webhooks[index]"
          @remove="removeWebhook(index)"
        />
      </template>
    </section>
  </div>
</template>
