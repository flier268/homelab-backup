<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { LoginMethods } from '../../api/types'
import type { LoginResult } from '../../composables/useSession'
import { noPassword, passkeyLoginFailure } from '../../domain/mfa'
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
const supported = passkeysSupported()
/** A passkey can sign in here (and this browser supports passkeys). */
const passkey = ref(false)
/** An administrator password is set (false: passkeys only). */
const hasPassword = ref(true)
const passkeyBusy = ref(false)

onMounted(async () => {
  try {
    const methods = await apiRequest<LoginMethods>('/api/login/methods', { allowUnauthorized: true })
    passkey.value = supported && methods.passkey
    hasPassword.value = methods.password !== false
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
    if (noPassword(e)) {
      hasPassword.value = false
      error.value = ''
    } else if (e instanceof ApiError && e.status === 401) {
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
    error.value = passkeyLoginFailure(e, hasPassword.value)
  } finally {
    passkeyBusy.value = false
  }
}
</script>

<template>
  <main class="login-view">
    <section class="panel login-panel">
      <img class="brand-mark" src="/favicon.svg" alt="" width="42" height="42" />
      <h2>登入 homelab-backup</h2>
      <template v-if="ticket">
        <TotpCodeStep
          :submit="(code) => loginTotp(ticket, code)"
          @back="backToPassword()"
          @expired="backToPassword"
        />
      </template>
      <template v-else-if="hasPassword">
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
      <template v-else>
        <p class="muted">這台主機沒有設定管理員密碼，只能用 passkey 登入。</p>
        <el-alert v-if="notice" :title="notice" type="info" :closable="false" show-icon />
        <div class="login-form">
          <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon class="login-error" />
          <el-button
            v-if="passkey"
            type="primary"
            size="large"
            class="login-passkey"
            :loading="passkeyBusy"
            @click="withPasskey"
          >
            使用 Passkey 登入
          </el-button>
          <el-alert
            v-else
            :title="supported ? '這個主機名稱沒有可用的 passkey' : '這個瀏覽器不支援 passkey'"
            type="warning"
            :closable="false"
            show-icon
          />
        </div>
        <p class="muted small">
          Passkey 只能在註冊時的主機名稱使用；請改用那個網址開啟。沒有可用的 passkey 時，在主機上執行
          <code>sudo backupctl web passwd</code> 重新設定密碼。
        </p>
      </template>
    </section>
  </main>
</template>
