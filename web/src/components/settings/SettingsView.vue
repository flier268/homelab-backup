<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import { ApiError } from '../../api/client'
import { useSession } from '../../composables/useSession'

const MIN_LENGTH = 12

const session = useSession()
const current = ref('')
const next = ref('')
const again = ref('')
const saving = ref(false)
const error = ref('')

const problem = computed(() => {
  if (next.value && [...next.value].length < MIN_LENGTH) return `新密碼至少要 ${MIN_LENGTH} 個字元`
  if (again.value && next.value !== again.value) return '兩次輸入的新密碼不一致'
  if (next.value && next.value === current.value) return '新密碼與目前的密碼相同'
  return ''
})

async function submit(): Promise<void> {
  if (problem.value || !current.value || !next.value || next.value !== again.value) return
  saving.value = true
  error.value = ''
  try {
    await session.changePassword(current.value, next.value)
    ElMessage.success('密碼已變更；其他瀏覽器的登入已全部結束')
    current.value = ''
    next.value = ''
    again.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    if (e instanceof ApiError && e.status === 403) error.value = '目前的密碼錯誤'
    else if (e instanceof ApiError && e.status === 429) error.value = `錯誤次數過多，請 ${e.retryAfter ?? 30} 秒後再試`
    else error.value = e instanceof Error ? e.message : String(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <main class="settings-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Settings</p>
        <h2>設定</h2>
      </div>
    </div>
    <section class="panel">
      <h3>變更管理員密碼</h3>
      <p class="muted small">
        這組密碼等同主機的 root 權限（服務的 hooks 以 root 執行）。變更後，所有已登入的瀏覽器都會被登出，這個分頁會自動以新密碼登入。
        也可以在主機上執行 <code>sudo backupctl web passwd</code>。
      </p>
      <el-form label-position="top" class="password-form" @submit.prevent="submit">
        <el-form-item label="目前的密碼">
          <el-input v-model="current" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-form-item :label="`新密碼（至少 ${MIN_LENGTH} 個字元）`">
          <el-input v-model="next" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-form-item label="再輸入一次新密碼" :error="problem">
          <el-input v-model="again" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
        <el-button
          class="top-gap"
          type="primary"
          native-type="submit"
          :loading="saving"
          :disabled="!current || !next || next !== again || !!problem"
        >
          變更密碼
        </el-button>
      </el-form>
    </section>
  </main>
</template>
