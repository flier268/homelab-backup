<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { LoginMethods } from '../../api/types'
import type { LoginResult } from '../../composables/useSession'
import { passkeyLoginFailure } from '../../domain/mfa'
import { passkeysSupported } from '../../domain/webauthn'
import TotpCodeStep from './TotpCodeStep.vue'

const props = defineProps<{
  notice: string
  login: (password: string) => Promise<LoginResult>
  loginTotp: (ticket: string, code: string) => Promise<void>
  loginPasskey: () => Promise<void>
}>()

const password = ref('')
const error = ref('')
const busy = ref(false)
/** The ticket of the second step (the authenticator app's code), or "". */
const ticket = ref('')
const passkey = ref(false)
const passkeyBusy = ref(false)

onMounted(async () => {
  if (!passkeysSupported()) return
  try {
    passkey.value = (await apiRequest<LoginMethods>('/api/login/methods', { allowUnauthorized: true })).passkey
  } catch {
    // the password still works
  }
})

async function submit(): Promise<void> {
  if (!password.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    const result = await props.login(password.value)
    password.value = ''
    if (result.secondFactor === 'totp') ticket.value = result.ticket
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      error.value = '密碼錯誤'
    } else if (e instanceof ApiError && e.status === 429) {
      error.value = `錯誤次數過多，請 ${e.retryAfter ?? 30} 秒後再試`
    } else {
      error.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    busy.value = false
  }
}

function backToPassword(message = ''): void {
  ticket.value = ''
  error.value = message
}

async function withPasskey(): Promise<void> {
  if (passkeyBusy.value) return
  passkeyBusy.value = true
  error.value = ''
  try {
    await props.loginPasskey()
  } catch (e) {
    error.value = passkeyLoginFailure(e)
  } finally {
    passkeyBusy.value = false
  }
}
</script>

<template>
  <main class="login-view">
    <section class="panel login-panel">
      <span class="brand-mark">HB</span>
      <h2>登入 homelab-backup</h2>
      <template v-if="ticket">
        <TotpCodeStep
          :submit="(code) => loginTotp(ticket, code)"
          @back="backToPassword()"
          @expired="backToPassword"
        />
      </template>
      <template v-else>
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
          <el-button v-if="passkey" size="large" class="login-passkey" :loading="passkeyBusy" @click="withPasskey">
            使用 Passkey 登入
          </el-button>
        </form>
        <p class="muted small">
          這組密碼等同主機的 root 權限（服務 hooks 以 root 執行）。從其他電腦連線請使用 SSH tunnel。
        </p>
      </template>
    </section>
  </main>
</template>
