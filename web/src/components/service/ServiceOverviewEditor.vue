<script setup lang="ts">
import { computed } from 'vue'
import { useOpenServiceInventory } from '../../composables/useServiceInventory'
import { useOpenComposeSummary } from '../../composables/useComposeSummary'
import type { RetentionConfig, ServiceManifest, ValidationIssue } from '../../domain/types'
import StringListEditor from '../shared/StringListEditor.vue'

const props = defineProps<{ server?: boolean; fileIssues?: ValidationIssue[] }>()
const { entries, error, loading, refresh } = useOpenServiceInventory()
const composeFiles = computed(() => (entries.value ?? [])
  .filter((entry) => entry.type === 'file' && entry.path !== 'backup.yaml' && /\.ya?ml$/i.test(entry.path))
  .map((entry) => entry.path))
const { summary: compose, error: composeReadError } = useOpenComposeSummary()
const composeErrors = computed(() => props.fileIssues?.filter((issue) => issue.path.startsWith('compose.files')) ?? [])

const model = defineModel<ServiceManifest>({ required: true })
const selectedComposeFiles = computed({
  get: () => model.value.compose?.files ?? ['compose.yaml'],
  set: (files) => {
    ensureCompose()
    model.value.compose!.files = files
  },
})
const composeEnvFile = computed({
  get: () => model.value.compose?.env_file ?? '',
  set: (value: string) => {
    if (value.trim()) {
      ensureCompose()
      model.value.compose!.env_file = value
    } else if (model.value.compose) {
      delete model.value.compose.env_file
    }
  },
})
model.value.schedule ??= { cron: '' }
model.value.retention ??= {}

const retentionFields: { key: keyof RetentionConfig; label: string }[] = [
  { key: 'keep_last', label: '最近幾份' },
  { key: 'keep_hourly', label: '每小時' },
  { key: 'keep_daily', label: '每日' },
  { key: 'keep_weekly', label: '每週' },
  { key: 'keep_monthly', label: '每月' },
  { key: 'keep_yearly', label: '每年' },
]

function ensureCompose(): void {
  model.value.compose ??= { files: ['compose.yaml'] }
}
</script>

<template>
  <div class="editor-stack">
    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">SERVICE</p>
          <h2>服務識別</h2>
        </div>
        <el-switch
          v-model="model.enabled"
          inline-prompt
          active-text="啟用"
          inactive-text="停用"
        />
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="穩定 Service ID">
            <el-input v-model="model.service" placeholder="minecraft" />
            <div class="field-help">這份備份設定的識別碼，用於 CLI、Restic tag 與備份狀態；不是 Docker 服務名稱，也不影響容器啟停。建立後（包括移動目錄時）不要更改。</div>
          </el-form-item>
          <el-form-item label="顯示名稱（選填）">
            <el-input v-model="model.name" placeholder="Minecraft Server" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">SCHEDULE</p>
          <h2>排程與重試</h2>
        </div>
        <el-switch
          v-model="model.schedule.enabled"
          inline-prompt
          active-text="排程"
          inactive-text="停用"
        />
      </div>
      <el-form label-position="top">
        <el-form-item label="Cron（分鐘 小時 日 月 星期）">
          <el-input v-model="model.schedule.cron" placeholder="0 */6 * * *" />
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="失敗後多久重試">
            <el-input v-model="model.schedule.retry_after" placeholder="30m" />
          </el-form-item>
          <el-form-item label="最多可延遲">
            <el-input v-model="model.schedule.max_lateness" placeholder="2h" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">RETENTION</p>
          <h2>快照保留策略</h2>
        </div>
      </div>
      <p class="section-copy">
        條件採聯集；符合任一規則就保留。若要嚴格只留固定份數，只設定「最近幾份」。
      </p>
      <div class="retention-grid">
        <el-form-item v-for="field in retentionFields" :key="field.key" :label="field.label">
          <el-input-number
            v-model="model.retention[field.key]"
            :min="0"
            :precision="0"
            controls-position="right"
          />
        </el-form-item>
      </div>
    </section>

    <section
      v-if="model.consistency?.mode !== 'files'"
      class="panel"
    >
      <div class="section-heading">
        <div>
          <p class="eyebrow">COMPOSE</p>
          <h2>Docker Compose</h2>
        </div>
      </div>
      <el-form v-if="model.compose || server" label-position="top">
        <el-form-item label="Compose files">
          <template v-if="server">
            <el-select
              v-model="selectedComposeFiles"
              aria-label="Compose files"
              multiple
              filterable
              allow-create
              :loading="loading"
              placeholder="選擇服務目錄中的 YAML，或輸入路徑"
            >
              <el-option v-for="file in composeFiles" :key="file" :label="file" :value="file" />
            </el-select>
            <p v-for="issue in composeErrors" :key="issue.path" class="error-text small">{{ issue.message }}</p>
            <p v-if="error" class="error-text small">{{ error }}</p>
            <p v-if="composeReadError && !composeErrors.length" class="error-text small">無法讀取 Compose 內容：{{ composeReadError }}</p>
            <div class="field-help">
              多個檔案會依序合併成同一個 Compose project。
              <template v-if="compose?.services.length">Docker 服務：{{ compose.services.join('、') }}</template>
            </div>
            <el-button text :loading="loading" @click="refresh?.()">重新掃描檔案</el-button>
          </template>
          <StringListEditor
            v-else
            v-model="selectedComposeFiles"
            placeholder="compose.yaml"
            :minimum="1"
          />
        </el-form-item>
        <el-form-item label="環境檔（選填）" :error="fileIssues?.find((issue) => issue.path === 'compose.env_file')?.message">
          <el-input v-model="composeEnvFile" placeholder=".env" />
          <div class="field-help">未設定時 backupctl 會明確使用空環境檔。</div>
        </el-form-item>
      </el-form>
      <el-button v-else type="primary" plain @click="ensureCompose">
        加入 Compose 設定
      </el-button>
    </section>
    <el-alert
      v-else
      title="純檔案模式沒有 Docker Compose 設定。"
      type="info"
      :closable="false"
      show-icon
    />
  </div>
</template>
