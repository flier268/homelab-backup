<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { MFAStatus } from '../../api/types'
import { useReauthGate } from '../../composables/useReauthGate'
import { useSession } from '../../composables/useSession'
import ConfirmActionDialog from './ConfirmActionDialog.vue'
import ReauthStep from './ReauthStep.vue'
import SettingsCard from './SettingsCard.vue'

const MIN_LENGTH = 12

/** GET /api/mfa, or null until it answers (a password is assumed then). */
const props = defineProps<{ status?: MFAStatus | null }>()
const emit = defineEmits<{ changed: [] }>()

const session = useSession()
/** false: passkeys only, the dialog sets a password instead of changing it. */
const hasPassword = computed(() => props.status?.password ?? true)
/** The server removes the password only with a passkey of this host name (the only way left to sign in here). */
const canRemove = computed(() => {
  const s = props.status
  return hasPassword.value && !!s && s.rp_id !== '' && s.passkeys.some((p) => p.rp_id === s.rp_id)
})
/** Why 移除密碼 is not offered although passkeys exist (on other host names). */
const removeNote = computed(() => {
  const s = props.status
  if (!hasPassword.value || !s || canRemove.value || !s.passkeys.length) return ''
  const hosts = [...new Set(s.passkeys.map((p) => p.rp_id))].join('、')
  const here = s.rp_id ? `這個主機名稱（${s.rp_id}）` : '這個網址'
  return `${here}沒有註冊的 passkey（passkey 註冊於 ${hosts}），所以不能在這裡移除密碼：請從 ${hosts} 開啟網頁移除，或先在這裡新增 passkey。`
})
const open = ref(false)
const removing = ref(false)
const gate = useReauthGate(open)
const next = ref('')
const again = ref('')
const saving = ref(false)
const error = ref('')

const problem = computed(() => {
  if (next.value && [...next.value].length < MIN_LENGTH) return `新密碼至少要 ${MIN_LENGTH} 個字元`
  if (again.value && next.value !== again.value) return '兩次輸入的新密碼不一致'
  return ''
})
const ready = computed(() => !problem.value && !!next.value && next.value === again.value)

watch(open, () => {
  next.value = ''
  again.value = ''
  error.value = ''
})

async function submit(): Promise<void> {
  if (!ready.value || saving.value) return
  saving.value = true
  error.value = ''
  const setting = !hasPassword.value
  try {
    await session.changePassword(next.value)
    open.value = false
    ElMessage.success(setting ? '已設定管理員密碼；其他瀏覽器的登入已全部結束' : '密碼已變更；其他瀏覽器的登入已全部結束')
    emit('changed')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    if (gate.expiredBy(e)) return
    if (e instanceof ApiError && e.status === 422 && e.message === 'the new password is the current one') {
      error.value = '新密碼與目前的密碼相同'
    } else if (e instanceof ApiError && e.status === 429) {
      error.value = `錯誤次數過多，請 ${e.retryAfter ?? 30} 秒後再試`
    } else {
      error.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    saving.value = false
  }
}

async function removePassword(): Promise<void> {
  await session.removePassword()
  ElMessage.success('已移除管理員密碼，之後只能用 passkey 登入；其他瀏覽器的登入已全部結束')
  emit('changed')
}
</script>

<template>
  <SettingsCard title="管理員密碼" :tag="hasPassword ? '已設定' : '未設定'" :tag-type="hasPassword ? 'success' : 'warning'">
    <template #description>
      <template v-if="hasPassword">等同主機的 root 權限（服務的 hooks 以 root 執行）。</template>
      <template v-else>目前只能用 passkey 登入。設定密碼後也能以密碼登入，並可再啟用兩步驟驗證。</template>
    </template>
    <p v-if="removeNote" class="muted small settings-card__note">{{ removeNote }}</p>
    <template #actions>
      <el-button @click="open = true">{{ hasPassword ? '變更密碼' : '設定密碼' }}</el-button>
      <el-button v-if="canRemove" type="danger" plain @click="removing = true">移除密碼</el-button>
    </template>
    <el-dialog v-model="open" :title="hasPassword ? '變更管理員密碼' : '設定管理員密碼'" width="480px" append-to-body>
      <ReauthStep
        v-if="!gate.confirmed.value"
        :key="gate.round.value"
        :notice="gate.notice.value"
        @confirmed="gate.confirm"
        @cancel="open = false"
      />
      <el-form v-else label-position="top" @submit.prevent="submit">
        <p class="muted small dialog-intro">
          {{ hasPassword ? '變更後' : '設定後' }}，所有已登入的瀏覽器都會被登出，這個分頁會自動以新的登入繼續。也可以在主機上執行
          <code>sudo backupctl web passwd</code>。
        </p>
        <el-form-item :label="`新密碼（至少 ${MIN_LENGTH} 個字元）`">
          <el-input v-model="next" type="password" show-password autofocus autocomplete="new-password" aria-label="新密碼" />
        </el-form-item>
        <el-form-item label="再輸入一次新密碼" :error="problem">
          <el-input v-model="again" type="password" show-password autocomplete="new-password" aria-label="再輸入一次新密碼" />
        </el-form-item>
        <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
        <div class="dialog-actions">
          <el-button @click="open = false">取消</el-button>
          <el-button type="primary" native-type="submit" :loading="saving" :disabled="!ready">
            {{ hasPassword ? '確認變更' : '設定密碼' }}
          </el-button>
        </div>
      </el-form>
    </el-dialog>
    <ConfirmActionDialog
      v-model="removing"
      title="移除管理員密碼"
      description="移除後只能用 passkey 登入。"
      submit-label="確認移除"
      :submit="removePassword"
    >
      <ul class="dialog-points">
        <li>從此只能用已註冊的 passkey 登入，passkey 只能在註冊時的主機名稱使用。</li>
        <li>兩步驟驗證（驗證器 App）會一併關閉：它是密碼之後的第二步。</li>
        <li>所有瀏覽器的登入都會結束，這個分頁會自動以新的登入繼續。</li>
        <li>無法再用 passkey 登入時，在主機上執行 <code>sudo backupctl web passwd</code> 重新設定密碼。</li>
      </ul>
    </ConfirmActionDialog>
  </SettingsCard>
</template>
