<script setup lang="ts">
import { ref } from 'vue'
import { ApiError } from '../../api/client'

const props = defineProps<{
  notice: string
  login: (password: string) => Promise<void>
}>()

const password = ref('')
const error = ref('')
const busy = ref(false)

async function submit(): Promise<void> {
  if (!password.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await props.login(password.value)
    password.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      error.value = '密碼錯誤'
    } else {
      error.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <main class="login-view">
    <section class="panel login-panel">
      <span class="brand-mark">HB</span>
      <h2>登入 homelab-backup</h2>
      <p class="muted">請輸入以 <code>sudo backupctl web passwd</code> 設定的管理員密碼。</p>
      <el-alert v-if="notice" :title="notice" type="info" :closable="false" show-icon />
      <form class="login-form" @submit.prevent="submit">
        <el-input
          v-model="password"
          type="password"
          placeholder="管理員密碼"
          autocomplete="current-password"
          show-password
          size="large"
          aria-label="管理員密碼"
        />
        <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon class="login-error" />
        <el-button type="primary" size="large" native-type="submit" :loading="busy" :disabled="!password">
          登入
        </el-button>
      </form>
      <p class="muted small">
        這組密碼等同主機的 root 權限（服務 hooks 以 root 執行）。從其他電腦連線請使用 SSH tunnel。
      </p>
    </section>
  </main>
</template>
