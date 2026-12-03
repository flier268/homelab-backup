<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, reactive, ref } from 'vue'
import type { Storage } from '../../api/types'
import { repositoryKind } from '../../domain/setup'
import { ENV_KEYS, writeEnv } from '../../domain/storage'
import ResticPasswordCard from '../storage/ResticPasswordCard.vue'
import RcloneCard from '../storage/RcloneCard.vue'
import { secretErrorText } from '../storage/secretError'

const props = defineProps<{ storage: Storage; credentialsReady: boolean }>()
const emit = defineEmits<{ changed: []; done: [] }>()

const kind = computed(() => repositoryKind(props.storage.repository ?? ''))
const envFields = computed(() => (kind.value === 's3' || kind.value === 'b2' ? ENV_KEYS[kind.value] : []))
const values = reactive<Record<string, string>>({})
const saving = ref(false)
const error = ref('')

async function writeCredentials(): Promise<void> {
  const set: Record<string, string> = {}
  for (const f of envFields.value) {
    if (values[f.key]) set[f.key] = values[f.key]
  }
  saving.value = true
  error.value = ''
  try {
    await writeEnv(set, [], props.storage.repository_env_file.version)
    for (const f of envFields.value) values[f.key] = ''
    ElMessage.success('已寫入憑證')
    emit('changed')
  } catch (e) {
    error.value = secretErrorText(e)
  } finally {
    saving.value = false
  }
}

const missingRequired = computed(() => envFields.value.some((f) => !f.optional && !values[f.key] && !props.storage.env_keys.includes(f.key)))
</script>

<template>
  <div class="setup-stack">
    <ResticPasswordCard :file="storage.password_file" hide-tasks @changed="emit('changed')" />

    <section v-if="envFields.length" class="panel">
      <h3>{{ kind === 's3' ? 'S3' : 'B2' }} 憑證</h3>
      <p class="muted small">
        寫入 {{ storage.repository_env_file.path ?? 'repository_env_file' }}（只能寫入，網頁不會顯示）。
        已設定：{{ storage.env_keys.length ? storage.env_keys.join('、') : '無' }}
      </p>
      <el-form label-position="top" @submit.prevent="writeCredentials">
        <el-form-item v-for="f in envFields" :key="f.key" :label="`${f.label}（${f.key}${f.optional ? '，選填' : ''}）`">
          <el-input
            v-model="values[f.key]"
            :type="f.key.includes('SECRET') || f.key.endsWith('KEY') ? 'password' : 'text'"
            show-password
            autocomplete="off"
            :placeholder="storage.env_keys.includes(f.key) ? '已設定；留空則不變' : ''"
          />
        </el-form-item>
        <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
        <el-button type="primary" native-type="submit" :loading="saving" :disabled="missingRequired">寫入憑證</el-button>
      </el-form>
    </section>

    <RcloneCard
      v-if="kind === 'rclone'"
      :file="storage.rclone_config"
      :remotes="storage.rclone_remotes"
      :version="storage.rclone_version"
      :required="storage.rclone_required"
      @changed="emit('changed')"
    />

    <section v-if="kind === 'sftp'" class="panel">
      <h3>SFTP 金鑰</h3>
      <p class="muted small">
        restic 以 root 身分透過 ssh 連線。請在主機上確認 <code>sudo ssh 使用者@主機</code> 可以不輸入密碼登入（金鑰放在 /root/.ssh），並已接受主機指紋。
      </p>
    </section>

    <div class="button-row">
      <el-button type="primary" :disabled="!storage.password_file.exists || !credentialsReady" @click="emit('done')">
        下一步
      </el-button>
      <span v-if="!storage.password_file.exists" class="muted small">先寫入 repository 密碼。</span>
      <span v-else-if="!credentialsReady" class="muted small">還缺少後端需要的憑證。</span>
    </div>
  </div>
</template>
