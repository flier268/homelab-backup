<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, reactive, ref } from 'vue'
import { GLOBAL_PATH_DEFAULTS } from '../../domain/defaults'
import { ABSENT, classifySaveError, formatLockHolder, saveFile } from '../../domain/files'
import {
  buildRepository,
  emptyRepositoryForm,
  HOST_ID,
  initialConfigYaml,
  REPOSITORY_TYPES,
  type RepositoryForm,
} from '../../domain/storage'
import { routeHash } from '../../composables/useHashNavigation'

const props = defineProps<{ configExists: boolean; configError: string | null; etag: string; isExample: boolean }>()
const emit = defineEmits<{ done: [] }>()

const hostId = ref('')
const servicesRoot = ref<string>(GLOBAL_PATH_DEFAULTS.services_root)
const repo = reactive<RepositoryForm>(emptyRepositoryForm())
const saving = ref(false)
const error = ref('')
const problems = ref<string[]>([])

const built = computed(() => buildRepository(repo))
const repository = computed(() => ('repository' in built.value ? built.value.repository : ''))
const typeHint = computed(() => REPOSITORY_TYPES.find((t) => t.type === repo.type)?.hint ?? '')
const yaml = computed(() =>
  initialConfigYaml({ hostId: hostId.value.trim(), repository: repository.value, type: repo.type, servicesRoot: servicesRoot.value.trim() }),
)
const ready = computed(() => HOST_ID.test(hostId.value.trim()) && repository.value !== '' && servicesRoot.value.startsWith('/'))

async function write(): Promise<void> {
  saving.value = true
  error.value = ''
  problems.value = []
  try {
    // The example "install" wrote is replaced; any other change since the
    // wizard loaded the file is a 412.
    await saveFile({ kind: 'global' }, yaml.value, props.isExample ? props.etag : ABSENT)
    ElMessage.success('已寫入 config.yaml')
    emit('done')
  } catch (e) {
    const f = classifySaveError(e)
    if (f.kind === 'signed-out') return
    if (f.kind === 'stale') error.value = 'config.yaml 剛被其他人修改（CLI 或另一個瀏覽器），請重新整理精靈。'
    else if (f.kind === 'locked') error.value = `備份、檢查或維護正在執行${formatLockHolder(f.lock)}，暫時無法寫入 config.yaml，請稍後再試。`
    else if (f.kind === 'invalid') {
      error.value = f.message
      problems.value = f.problems
    } else error.value = f.message
  } finally {
    saving.value = false
  }
}

const needs = computed(() => ({
  host: ['sftp', 'rest', 's3'].includes(repo.type),
  user: ['sftp', 'rest'].includes(repo.type),
  bucket: ['s3', 'b2', 'rclone'].includes(repo.type),
}))
</script>

<template>
  <section class="panel">
    <template v-if="configExists && !configError">
      <h3>已有 config.yaml</h3>
      <p class="muted">這台主機已經設定過 host_id 與 repository。要修改請到 <a :href="routeHash('editor', 'global')">設定編輯器</a>。</p>
      <el-button type="primary" @click="emit('done')">下一步</el-button>
    </template>
    <template v-else-if="configExists">
      <el-alert type="error" :closable="false" show-icon :title="`config.yaml 有錯誤：${configError}`" />
      <p class="muted top-gap">請到 <a :href="routeHash('editor', 'global')">設定編輯器</a> 從伺服器開啟 config.yaml 修正後，再回到這裡。</p>
    </template>
    <el-form v-else label-position="top" @submit.prevent="write">
      <div class="inline-row">
        <el-form-item label="主機識別 host_id（snapshot 會以它標記）">
          <el-input v-model="hostId" placeholder="server-a" />
        </el-form-item>
        <el-form-item label="服務目錄 services_root（各服務的 compose 檔所在）">
          <el-input v-model="servicesRoot" />
        </el-form-item>
      </div>
      <el-form-item label="備份要存到哪裡">
        <el-radio-group v-model="repo.type">
          <el-radio-button v-for="t in REPOSITORY_TYPES" :key="t.type" :value="t.type">{{ t.label }}</el-radio-button>
        </el-radio-group>
      </el-form-item>
      <p v-if="typeHint" class="muted small">{{ typeHint }}</p>
      <div class="inline-row">
        <el-form-item v-if="needs.host" :label="repo.type === 'sftp' ? '主機' : '位址（http 或 https 開頭）'">
          <el-input v-model="repo.host" :placeholder="repo.type === 'sftp' ? 'nas.lan' : 'https://nas.lan:8000'" />
        </el-form-item>
        <el-form-item v-if="needs.user" label="使用者（選填）">
          <el-input v-model="repo.user" />
        </el-form-item>
        <el-form-item v-if="repo.type === 'rest'" label="密碼（選填，會寫在 config.yaml 的網址中）">
          <el-input v-model="repo.password" type="password" show-password autocomplete="off" />
        </el-form-item>
        <el-form-item v-if="needs.bucket" :label="repo.type === 'rclone' ? 'rclone remote 名稱' : 'Bucket'">
          <el-input v-model="repo.bucket" :placeholder="repo.type === 'rclone' ? 'onedrive' : 'my-backups'" />
        </el-form-item>
        <el-form-item :label="repo.type === 'local' ? '目錄（絕對路徑）' : '路徑'">
          <el-input v-model="repo.path" :placeholder="repo.type === 'local' ? '/mnt/backup/restic' : 'restic/server-a'" />
        </el-form-item>
      </div>
      <p v-if="'error' in built" class="muted small">{{ built.error }}</p>
      <template v-else>
        <p class="small">repository：<code>{{ repository }}</code></p>
        <el-input :model-value="yaml" type="textarea" :rows="7" readonly aria-label="將寫入的 config.yaml" />
        <p class="muted small">其他路徑使用 backupctl 的預設值，之後可在設定編輯器調整。</p>
      </template>
      <el-alert v-if="error" class="top-gap" type="error" :closable="false" show-icon :title="error">
        <ul v-if="problems.length" class="problem-list">
          <li v-for="p in problems" :key="p">{{ p }}</li>
        </ul>
      </el-alert>
      <el-button class="top-gap" type="primary" native-type="submit" :disabled="!ready" :loading="saving">
        寫入 config.yaml
      </el-button>
    </el-form>
  </section>
</template>
