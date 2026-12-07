<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { ref } from 'vue'
import type { SecretFile, TaskKind } from '../../api/types'
import { formatTime } from '../../domain/format'
import { forgetReauth, reauthLive, reauthRequired } from '../../domain/mfa'
import { writeResticPassword } from '../../domain/storage'
import { startTask, taskErrorText } from '../../domain/tasks'
import ReauthStep from '../settings/ReauthStep.vue'
import FixHint from '../shared/FixHint.vue'
import { secretErrorText } from './secretError'

const props = defineProps<{ file: SecretFile; hideTasks?: boolean }>()
const emit = defineEmits<{ changed: [] }>()

const password = ref('')
const confirmPassword = ref('')
const saving = ref(false)
const error = ref('')
const written = ref(false)
/** The identity confirmation (the session's window has passed). */
const confirming = ref(false)
/** Changes on every opening of the confirmation, to start it afresh. */
const round = ref(0)

function confirmFirst(): void {
  round.value++
  confirming.value = true
}

/**
 * Writes the file while the session's confirmation window lives; otherwise
 * the confirmation opens first, and again when the server says the window
 * has passed (reauth_required), and the write follows it.
 */
async function save(): Promise<void> {
  error.value = ''
  if (!password.value || password.value !== confirmPassword.value) {
    error.value = '兩次輸入的 repository 密碼不一致'
    return
  }
  if (reauthLive()) await write()
  else confirmFirst()
}

async function write(): Promise<void> {
  saving.value = true
  try {
    await writeResticPassword(password.value, props.file.version)
    written.value = true
    password.value = ''
    confirmPassword.value = ''
    ElMessage.success('已寫入 repository 密碼檔')
    emit('changed')
  } catch (e) {
    if (reauthRequired(e)) {
      forgetReauth()
      confirmFirst()
      return
    }
    error.value = secretErrorText(e)
  } finally {
    saving.value = false
  }
}

function confirmed(): void {
  confirming.value = false
  void write()
}

async function run(kind: TaskKind): Promise<void> {
  try {
    await startTask({ kind })
  } catch (e) {
    const msg = taskErrorText(e)
    if (msg) ElMessage.error(msg)
  }
}
</script>

<template>
  <section class="panel">
    <div class="section-heading">
      <div>
        <p class="eyebrow">password_file</p>
        <h3>Repository 密碼</h3>
      </div>
      <el-tag :type="file.exists ? 'success' : 'danger'">{{ file.exists ? '已設定' : '尚未設定' }}</el-tag>
    </div>
    <p class="muted small">
      {{ file.path ?? '（未設定）' }}
      <template v-if="file.modified_at">· 修改於 {{ formatTime(file.modified_at) }}</template>
    </p>
    <el-alert v-if="file.error" :title="file.error" type="error" :closable="false" show-icon>
      <FixHint :remediation="file" />
    </el-alert>
    <el-alert
      type="info"
      :closable="false"
      show-icon
      title="這裡只會寫入密碼檔，不會變更 repository 的金鑰。用於新建 repository 之前，或主機重建後接回既有的 repository；舊檔會保留為 .bak。密碼寫入後無法從網頁讀回，請另外妥善保存。"
    />
    <el-form label-position="top" class="top-gap" @submit.prevent="save">
      <div class="inline-row">
        <el-form-item label="Repository 密碼">
          <el-input v-model="password" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-form-item label="再輸入一次">
          <el-input v-model="confirmPassword" type="password" show-password autocomplete="new-password" />
        </el-form-item>
      </div>
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <div class="button-row top-gap">
        <el-button
          type="primary"
          native-type="submit"
          :loading="saving"
          :disabled="!password"
        >
          {{ file.exists ? '取代密碼檔' : '寫入密碼檔' }}
        </el-button>
      </div>
    </el-form>
    <div v-if="!hideTasks && (written || file.exists)" class="button-row top-gap">
      <span class="muted small">接著：</span>
      <el-button size="small" @click="run('repo-test')">測試連線</el-button>
      <el-button size="small" @click="run('repo-init')">初始化新的 repository</el-button>
    </div>
    <el-dialog v-model="confirming" title="確認身分" width="480px" append-to-body>
      <ReauthStep :key="round" @confirmed="confirmed" @cancel="confirming = false">
        寫入 repository 密碼檔前，請先確認身分（5 分鐘內不再詢問）。
      </ReauthStep>
    </el-dialog>
  </section>
</template>
