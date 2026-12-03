<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { ref } from 'vue'
import { formatTime } from '../../domain/format'
import { disableTOTP } from '../../domain/mfa'
import ConfirmActionDialog from './ConfirmActionDialog.vue'
import SettingsCard from './SettingsCard.vue'
import TotpSetupDialog from './TotpSetupDialog.vue'

const props = withDefaults(
  defineProps<{
    enabled: boolean
    enabledAt: string | null
    /** An administrator password is set: the authenticator app is a step after it. */
    passwordSet?: boolean
  }>(),
  { passwordSet: true },
)
const emit = defineEmits<{ changed: [] }>()

const enabling = ref(false)
const disabling = ref(false)

async function disable(): Promise<void> {
  await disableTOTP()
  ElMessage.success('兩步驟驗證已關閉；其他瀏覽器的登入已結束')
  emit('changed')
}
</script>

<template>
  <SettingsCard
    title="兩步驟驗證"
    :tag="props.enabled ? '已啟用' : '未啟用'"
    :tag-type="props.enabled ? 'success' : 'info'"
  >
    <template #description>登入時在密碼之後，再輸入手機驗證器 App 的 6 位數驗證碼。</template>
    <p v-if="props.enabled" class="muted small settings-card__note">自 {{ formatTime(props.enabledAt) }} 起啟用</p>
    <p v-else-if="!props.passwordSet" class="muted small settings-card__note">
      目前沒有設定管理員密碼（只用 passkey 登入）：驗證碼是密碼之後的第二步，請先設定密碼再啟用。
    </p>
    <template #actions>
      <el-button v-if="props.enabled" type="danger" plain @click="disabling = true">關閉</el-button>
      <el-button v-else type="primary" :disabled="!props.passwordSet" @click="enabling = true">啟用</el-button>
    </template>
    <TotpSetupDialog v-model="enabling" @enabled="emit('changed')" />
    <ConfirmActionDialog
      v-model="disabling"
      title="關閉兩步驟驗證"
      description="關閉後，登入只需要管理員密碼（或 passkey）；其他瀏覽器的登入會結束。"
      submit-label="確認關閉"
      :submit="disable"
    />
  </SettingsCard>
</template>
