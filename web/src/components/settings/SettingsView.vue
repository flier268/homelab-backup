<script setup lang="ts">
import { onMounted, ref } from 'vue'
import type { MFAStatus } from '../../api/types'
import { loadMFA, mfaErrorText } from '../../domain/mfa'
import PasskeysCard from './PasskeysCard.vue'
import PasswordChangeCard from './PasswordChangeCard.vue'
import TwoFactorCard from './TwoFactorCard.vue'

const mfa = ref<MFAStatus | null>(null)
const mfaError = ref('')

async function reloadMFA(): Promise<void> {
  try {
    mfa.value = await loadMFA()
    mfaError.value = ''
  } catch (e) {
    mfaError.value = mfaErrorText(e)
  }
}

onMounted(reloadMFA)
</script>

<template>
  <main class="settings-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Settings</p>
        <h2>設定</h2>
      </div>
    </div>
    <PasswordChangeCard :status="mfa" @changed="reloadMFA" />
    <el-alert v-if="mfaError" :title="mfaError" type="error" :closable="false" show-icon />
    <template v-if="mfa">
      <TwoFactorCard
        :enabled="mfa.totp"
        :enabled-at="mfa.totp_enabled_at"
        :password-set="mfa.password"
        @changed="reloadMFA"
      />
      <PasskeysCard :status="mfa" @changed="reloadMFA" />
    </template>
  </main>
</template>
