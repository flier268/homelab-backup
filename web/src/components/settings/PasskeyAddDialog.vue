<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'
import { useReauthGate } from '../../composables/useReauthGate'
import { addPasskey, mfaErrorText } from '../../domain/mfa'
import { guessPasskeyName } from '../../domain/webauthn'
import ReauthStep from './ReauthStep.vue'

const props = defineProps<{ modelValue: boolean; rpId: string }>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; added: [] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const defaultName = () => guessPasskeyName(typeof navigator === 'undefined' ? '' : navigator.userAgent)
const gate = useReauthGate(visible)
const name = ref(defaultName())
const busy = ref(false)
const error = ref('')

watch(visible, () => {
  name.value = defaultName()
  error.value = ''
})

async function add(): Promise<void> {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    const added = await addPasskey(name.value)
    visible.value = false
    ElMessage.success(`已新增 passkey「${added.name}」；其他瀏覽器的登入已結束`)
    emit('added')
  } catch (e) {
    if (gate.expiredBy(e)) return
    error.value = mfaErrorText(e)
    if (!error.value) visible.value = false
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="新增 Passkey" width="480px" append-to-body>
    <ReauthStep
      v-if="!gate.confirmed.value"
      :key="gate.round.value"
      :notice="gate.notice.value"
      @confirmed="gate.confirm"
      @cancel="visible = false"
    />
    <el-form v-else label-position="top" @submit.prevent="add">
      <p class="muted small dialog-intro">
        按下「建立」後，瀏覽器會請你用指紋、臉部辨識或裝置 PIN 確認。Passkey 只能在建立時的主機名稱使用：
        在這裡建立的屬於 <code>{{ rpId }}</code>。新增後，其他瀏覽器的登入會結束。
      </p>
      <el-form-item label="名稱">
        <el-input v-model="name" maxlength="64" placeholder="Passkey" autofocus aria-label="Passkey 名稱" />
      </el-form-item>
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <div class="dialog-actions">
        <el-button @click="visible = false">取消</el-button>
        <el-button type="primary" native-type="submit" :loading="busy">建立</el-button>
      </div>
    </el-form>
  </el-dialog>
</template>
