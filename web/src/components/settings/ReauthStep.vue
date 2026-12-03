<script setup lang="ts">
import { ref } from 'vue'
import { mfaErrorText, reauth } from '../../domain/mfa'

defineProps<{
  /** Why the password is asked again (e.g. the confirmation expired). */
  notice?: string
}>()
const emit = defineEmits<{ confirmed: []; cancel: [] }>()

const password = ref('')
const error = ref('')
const busy = ref(false)

async function confirm(): Promise<void> {
  if (!password.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await reauth(password.value)
    emit('confirmed')
  } catch (e) {
    error.value = mfaErrorText(e)
    // 401: this browser is being signed out; the sign-in page says why.
    if (!error.value) emit('cancel')
  } finally {
    password.value = ''
    busy.value = false
  }
}
</script>

<template>
  <el-form label-position="top" @submit.prevent="confirm">
    <p class="muted small dialog-intro"><slot>請先輸入管理員密碼確認身分。</slot></p>
    <el-alert v-if="notice" :title="notice" type="warning" :closable="false" show-icon class="dialog-notice" />
    <el-form-item label="管理員密碼">
      <el-input
        v-model="password"
        type="password"
        show-password
        autofocus
        autocomplete="current-password"
        aria-label="確認身分的管理員密碼"
      />
    </el-form-item>
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <div class="dialog-actions">
      <el-button @click="emit('cancel')">取消</el-button>
      <el-button type="primary" native-type="submit" :loading="busy" :disabled="!password">繼續</el-button>
    </div>
  </el-form>
</template>
