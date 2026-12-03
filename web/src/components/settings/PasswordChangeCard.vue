<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import { useReauthGate } from '../../composables/useReauthGate'
import { useSession } from '../../composables/useSession'
import ReauthStep from './ReauthStep.vue'
import SettingsCard from './SettingsCard.vue'

const MIN_LENGTH = 12

const session = useSession()
const open = ref(false)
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
  try {
    await session.changePassword(next.value)
    open.value = false
    ElMessage.success('密碼已變更；其他瀏覽器的登入已全部結束')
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
</script>

<template>
  <SettingsCard title="管理員密碼" tag="已設定" tag-type="success">
    <template #description>等同主機的 root 權限（服務的 hooks 以 root 執行）。</template>
    <template #actions>
      <el-button @click="open = true">變更密碼</el-button>
    </template>
    <el-dialog v-model="open" title="變更管理員密碼" width="480px" append-to-body>
      <ReauthStep
        v-if="!gate.confirmed.value"
        :key="gate.round.value"
        :notice="gate.notice.value"
        @confirmed="gate.confirm"
        @cancel="open = false"
      >
        請先輸入目前的管理員密碼確認身分。
      </ReauthStep>
      <el-form v-else label-position="top" @submit.prevent="submit">
        <p class="muted small dialog-intro">
          變更後，所有已登入的瀏覽器都會被登出，這個分頁會自動以新密碼登入。也可以在主機上執行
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
          <el-button type="primary" native-type="submit" :loading="saving" :disabled="!ready">確認變更</el-button>
        </div>
      </el-form>
    </el-dialog>
  </SettingsCard>
</template>
