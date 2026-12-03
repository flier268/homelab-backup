<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useReauthGate } from '../../composables/useReauthGate'
import { mfaErrorText } from '../../domain/mfa'
import ReauthStep from './ReauthStep.vue'

const props = withDefaults(
  defineProps<{
    modelValue: boolean
    title: string
    /** What happens, shown on the second step (the default slot adds details). */
    description: string
    submitLabel?: string
    /** Runs after the identity was confirmed; a rejection is shown in the dialog. */
    submit: () => Promise<unknown>
  }>(),
  { submitLabel: '確認' },
)
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})
const gate = useReauthGate(visible)
const error = ref('')
const submitting = ref(false)

watch(visible, () => {
  error.value = ''
})

async function run(): Promise<void> {
  if (submitting.value) return
  submitting.value = true
  error.value = ''
  try {
    await props.submit()
    visible.value = false
  } catch (e) {
    if (gate.expiredBy(e)) return
    error.value = mfaErrorText(e)
    if (!error.value) visible.value = false
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="title" width="480px" append-to-body>
    <ReauthStep
      v-if="!gate.confirmed.value"
      :key="gate.round.value"
      :notice="gate.notice.value"
      @confirmed="gate.confirm"
      @cancel="visible = false"
    />
    <template v-else>
      <el-alert :title="description" type="warning" show-icon :closable="false">
        <template v-if="$slots.default" #default><slot /></template>
      </el-alert>
      <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" class="top-gap" />
      <div class="dialog-actions">
        <el-button @click="visible = false">取消</el-button>
        <el-button type="danger" :loading="submitting" @click="run">{{ submitLabel }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>
