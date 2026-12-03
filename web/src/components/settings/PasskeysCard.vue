<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref } from 'vue'
import type { MFAStatus, PasskeyInfo } from '../../api/types'
import { formatTime } from '../../domain/format'
import { passkeyProblemText, removePasskey } from '../../domain/mfa'
import { passkeysSupported } from '../../domain/webauthn'
import ConfirmActionDialog from './ConfirmActionDialog.vue'
import PasskeyAddDialog from './PasskeyAddDialog.vue'
import SettingsCard from './SettingsCard.vue'

const props = defineProps<{ status: MFAStatus }>()
const emit = defineEmits<{ changed: [] }>()

const supported = passkeysSupported()
const adding = ref(false)
const removing = ref<PasskeyInfo | null>(null)

/** Why 新增 Passkey is not offered here ("" when it is). */
const unavailable = computed(() => {
  const problem = passkeyProblemText(props.status.passkey_problem, window.location.port)
  if (problem) return problem
  return supported ? '' : '這個瀏覽器不支援 passkey，請改用較新的瀏覽器新增'
})
/** Without a password the last passkey is the only way to sign in. */
const lastKey = computed(() => !props.status.password && props.status.passkeys.length === 1)
const removeOpen = computed({
  get: () => removing.value !== null,
  set: (open: boolean) => {
    if (!open) removing.value = null
  },
})

async function remove(): Promise<void> {
  const target = removing.value
  if (!target) return
  await removePasskey(target.id)
  ElMessage.success(`已移除 passkey「${target.name}」；其他瀏覽器的登入已結束`)
  emit('changed')
}
</script>

<template>
  <SettingsCard
    title="Passkey"
    :tag="`${status.passkeys.length} 個`"
    :tag-type="status.passkeys.length ? 'success' : 'info'"
  >
    <template #description>以裝置的指紋、臉部辨識或 PIN 登入，不需要輸入密碼。</template>
    <ul v-if="status.passkeys.length" class="passkey-list">
      <li v-for="key in status.passkeys" :key="key.id">
        <div>
          <div>
            <strong>{{ key.name }}</strong>
            <el-tag size="small" :type="key.rp_id === status.rp_id ? 'primary' : 'info'">{{ key.rp_id }}</el-tag>
          </div>
          <div class="muted small">
            建立於 {{ formatTime(key.created) }} · 上次使用 {{ key.last_used ? formatTime(key.last_used) : '尚未使用' }}
          </div>
        </div>
        <el-button size="small" type="danger" plain :disabled="lastKey" @click="removing = key">移除</el-button>
      </li>
    </ul>
    <p v-if="lastKey" class="muted small settings-card__note">
      目前沒有設定管理員密碼，這是唯一的登入方式，不能移除最後一個 passkey；請先設定密碼或新增另一個 passkey。
    </p>
    <p v-if="unavailable" class="muted small settings-card__note">{{ unavailable }}</p>
    <template v-if="!unavailable" #actions>
      <el-button type="primary" @click="adding = true">新增 Passkey</el-button>
    </template>
    <PasskeyAddDialog v-model="adding" :rp-id="status.rp_id" @added="emit('changed')" />
    <ConfirmActionDialog
      v-model="removeOpen"
      title="移除 passkey"
      :description="`移除「${removing?.name ?? ''}」後就不能再用它登入；其他瀏覽器的登入會結束。`"
      submit-label="確認移除"
      :submit="remove"
    />
  </SettingsCard>
</template>
