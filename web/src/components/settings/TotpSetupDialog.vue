<script setup lang="ts">
import { ElMessage } from 'element-plus'
import QRCode from 'qrcode'
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { TOTPSetup } from '../../api/types'
import { useReauthGate } from '../../composables/useReauthGate'
import { enableTOTP, groupSecret, mfaErrorText, normalizeCode, setupTOTP } from '../../domain/mfa'
import ReauthStep from './ReauthStep.vue'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; enabled: [] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const gate = useReauthGate(visible)
const code = ref('')
const setup = ref<TOTPSetup | null>(null)
const qr = ref('')
const busy = ref(false)
const error = ref('')
const canCopy = typeof navigator !== 'undefined' && !!navigator.clipboard
const codeReady = computed(() => normalizeCode(code.value).length === 6)

function reset(): void {
  code.value = ''
  setup.value = null
  qr.value = ''
  error.value = ''
}

watch(visible, reset)

/** After the password was confirmed: a new secret and its QR code. */
async function start(): Promise<void> {
  gate.confirm()
  busy.value = true
  error.value = ''
  try {
    const answer = await setupTOTP()
    qr.value = await QRCode.toDataURL(answer.uri, { margin: 1, width: 200, errorCorrectionLevel: 'M' })
    setup.value = answer
  } catch (e) {
    if (gate.expiredBy(e)) return
    error.value = mfaErrorText(e)
    if (!error.value) visible.value = false
  } finally {
    busy.value = false
  }
}

async function enable(): Promise<void> {
  if (!codeReady.value || busy.value) return
  busy.value = true
  error.value = ''
  try {
    await enableTOTP(code.value)
    visible.value = false
    ElMessage.success('兩步驟驗證已啟用；其他瀏覽器的登入已結束')
    emit('enabled')
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      reset()
      gate.restart('設定已逾時（10 分鐘），請重新輸入密碼開始')
    } else if (e instanceof ApiError && e.status === 422) {
      error.value = '驗證碼錯誤，請確認手機與伺服器的時間正確'
      code.value = ''
    } else {
      error.value = mfaErrorText(e)
      if (!error.value) visible.value = false
    }
  } finally {
    busy.value = false
  }
}

async function copySecret(): Promise<void> {
  if (!setup.value) return
  try {
    await navigator.clipboard.writeText(setup.value.secret)
    ElMessage.success('已複製金鑰')
  } catch {
    ElMessage.warning('無法複製，請手動選取金鑰')
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="啟用兩步驟驗證" width="520px" append-to-body>
    <el-steps :active="gate.confirmed.value ? 1 : 0" finish-status="success" simple class="totp-steps">
      <el-step title="確認身分" />
      <el-step title="掃描並輸入驗證碼" />
    </el-steps>

    <ReauthStep
      v-if="!gate.confirmed.value"
      :key="gate.round.value"
      :notice="gate.notice.value"
      @confirmed="start"
      @cancel="visible = false"
    >
      啟用後，登入時在密碼之後還要輸入手機驗證器 App（Google Authenticator、Microsoft Authenticator、1Password 等）的 6 位數驗證碼，
      其他瀏覽器的登入會結束。手機遺失時，請在主機上執行 <code>sudo backupctl web 2fa reset</code>。請先輸入管理員密碼確認身分。
    </ReauthStep>

    <div v-else-if="!setup" class="dialog-loading">
      <p v-if="busy" class="muted small">正在產生金鑰…</p>
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <div class="dialog-actions">
        <el-button @click="visible = false">取消</el-button>
      </div>
    </div>

    <el-form v-else label-position="top" @submit.prevent="enable">
      <p class="small">用驗證器 App 掃描 QR code：</p>
      <img class="mfa-qr" :src="qr" alt="驗證器 App 的 QR code" />
      <p class="muted small">無法掃描時，在 App 中手動輸入金鑰：</p>
      <div class="button-row">
        <code class="mfa-secret">{{ groupSecret(setup.secret) }}</code>
        <el-button v-if="canCopy" size="small" @click="copySecret">複製</el-button>
      </div>
      <el-form-item label="App 顯示的 6 位數驗證碼" class="top-gap">
        <el-input
          v-model="code"
          placeholder="000000"
          autocomplete="one-time-code"
          inputmode="numeric"
          maxlength="7"
          class="otp-input"
          aria-label="驗證器 App 的驗證碼"
        />
      </el-form-item>
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <div class="dialog-actions">
        <el-button @click="visible = false">取消</el-button>
        <el-button type="primary" native-type="submit" :loading="busy" :disabled="!codeReady">啟用</el-button>
      </div>
    </el-form>
  </el-dialog>
</template>
