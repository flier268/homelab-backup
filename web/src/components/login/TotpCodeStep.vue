<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { normalizeCode, totpLoginFailure } from '../../domain/mfa'

const props = defineProps<{
  /** Exchanges the code (and the parent's ticket) for the session. */
  submit: (code: string) => Promise<void>
}>()
const emit = defineEmits<{
  back: []
  /** The ticket is gone: back to the password with this message. */
  expired: [message: string]
}>()

const code = ref('')
const error = ref('')
const busy = ref(false)
const ready = computed(() => normalizeCode(code.value).length === 6)
const input = ref<{ focus: () => void } | null>(null)

// autofocus alone works once per page at most; this step can come back.
function focus(): void {
  void nextTick(() => input.value?.focus())
}

onMounted(focus)

async function verify(): Promise<void> {
  if (!ready.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await props.submit(normalizeCode(code.value))
  } catch (e) {
    const failure = totpLoginFailure(e)
    if (failure.backToPassword) {
      emit('expired', failure.message)
      return
    }
    error.value = failure.message
    code.value = ''
    focus()
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="login-step">
    <h3>兩步驟驗證</h3>
    <p class="muted small">請輸入手機驗證器 App 中 homelab-backup 的 6 位數驗證碼。</p>
  </div>
  <form class="login-form" @submit.prevent="verify">
    <el-input
      ref="input"
      v-model="code"
      placeholder="000000"
      autocomplete="one-time-code"
      inputmode="numeric"
      maxlength="7"
      autofocus
      size="large"
      aria-label="驗證碼"
      class="otp-input"
    />
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon class="login-error" />
    <el-button type="primary" size="large" native-type="submit" :loading="busy" :disabled="!ready">驗證</el-button>
    <el-button size="large" text @click="emit('back')">← 返回輸入密碼</el-button>
  </form>
  <p class="muted small">手機遺失時，在主機上執行 <code>sudo backupctl web 2fa reset</code>。</p>
</template>
