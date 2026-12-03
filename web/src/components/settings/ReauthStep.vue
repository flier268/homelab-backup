<script setup lang="ts">
// Confirms this session's identity (the next five minutes): with the
// administrator password, or with a passkey of this host name. Without a
// password (passkeys only) the passkey is the only way.
import { nextTick, onMounted, ref } from 'vue'
import {
  confirmMethods,
  loadMFA,
  mfaErrorText,
  noPassword,
  passkeyReauthFailure,
  reauth,
  reauthPasskey,
  type ConfirmMethods,
} from '../../domain/mfa'

defineProps<{
  /** Why the confirmation is asked again (e.g. it expired). */
  notice?: string
}>()
const emit = defineEmits<{ confirmed: []; cancel: [] }>()

const port = typeof window === 'undefined' ? '' : window.location.port
/** When GET /api/mfa fails: the password only. */
const methods = ref<ConfirmMethods>({ password: true, passkey: false, passkeyNote: '' })
const loaded = ref(false)
const password = ref('')
const error = ref('')
const busy = ref(false)
const passkeyBusy = ref(false)
const passwordInput = ref<{ focus: () => void } | null>(null)

onMounted(async () => {
  try {
    methods.value = confirmMethods(await loadMFA(), undefined, port)
  } catch {
    // the password still works
  } finally {
    loaded.value = true
    await nextTick()
    passwordInput.value?.focus()
  }
})

async function confirm(): Promise<void> {
  if (!password.value || busy.value || passkeyBusy.value) return
  busy.value = true
  error.value = ''
  try {
    await reauth(password.value)
    emit('confirmed')
  } catch (e) {
    if (noPassword(e)) {
      // The password was removed meanwhile: passkeys only.
      try {
        methods.value = confirmMethods(await loadMFA(), undefined, port)
      } catch {
        methods.value = { ...methods.value, password: false }
      }
    }
    error.value = mfaErrorText(e)
    // 401: this browser is being signed out; the sign-in page says why.
    if (!error.value) emit('cancel')
  } finally {
    password.value = ''
    busy.value = false
  }
}

async function withPasskey(): Promise<void> {
  if (busy.value || passkeyBusy.value) return
  passkeyBusy.value = true
  error.value = ''
  try {
    await reauthPasskey()
    emit('confirmed')
  } catch (e) {
    error.value = passkeyReauthFailure(e, port)
  } finally {
    passkeyBusy.value = false
  }
}
</script>

<template>
  <el-form label-position="top" @submit.prevent="confirm">
    <p class="muted small dialog-intro">
      <slot />
      <template v-if="!loaded">正在確認可用的身分確認方式…</template>
      <template v-else-if="methods.password && methods.passkey">請輸入管理員密碼，或使用 passkey 確認身分。</template>
      <template v-else-if="methods.password">請輸入管理員密碼確認身分。</template>
      <template v-else-if="methods.passkey">目前沒有設定管理員密碼，請使用 passkey 確認身分。</template>
    </p>
    <el-alert v-if="notice" :title="notice" type="warning" :closable="false" show-icon class="dialog-notice" />
    <el-form-item v-if="loaded && methods.password" label="管理員密碼">
      <el-input
        ref="passwordInput"
        v-model="password"
        type="password"
        show-password
        autofocus
        autocomplete="current-password"
        aria-label="確認身分的管理員密碼"
      />
    </el-form-item>
    <el-alert
      v-if="loaded && methods.passkeyNote"
      :title="methods.passkeyNote"
      :type="methods.password ? 'info' : 'warning'"
      :closable="false"
      show-icon
      class="dialog-notice"
    />
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <div class="dialog-actions">
      <el-button @click="emit('cancel')">取消</el-button>
      <el-button
        v-if="loaded && methods.passkey"
        :type="methods.password ? 'default' : 'primary'"
        :loading="passkeyBusy"
        @click="withPasskey"
      >
        使用 Passkey 確認
      </el-button>
      <el-button
        v-if="loaded && methods.password"
        type="primary"
        native-type="submit"
        :loading="busy"
        :disabled="!password"
      >
        繼續
      </el-button>
    </div>
  </el-form>
</template>
