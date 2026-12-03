<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { confirmMatches, destructiveFailure, type Confirmation } from '../../domain/destructive'

const props = withDefaults(
  defineProps<{
    modelValue: boolean
    title: string
    /** What will be destroyed or replaced. */
    description: string
    /** The word the user must type. */
    word: string
    /** The command the server will run, shown for reference. */
    command?: string
    submitLabel?: string
    /** Starts the task; a rejection is shown in the dialog, which stays open. */
    submit: (confirmation: Confirmation) => Promise<unknown>
  }>(),
  { command: '', submitLabel: '確認執行' },
)
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const typed = ref('')
const password = ref('')
const error = ref('')
const submitting = ref(false)

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})
const matches = computed(() => confirmMatches(typed.value, props.word))
const canSubmit = computed(() => matches.value && password.value !== '' && !submitting.value)

function reset(): void {
  typed.value = ''
  password.value = ''
  error.value = ''
}

watch(visible, reset)

async function confirm(): Promise<void> {
  if (!canSubmit.value) return
  submitting.value = true
  error.value = ''
  try {
    await props.submit({ confirm: typed.value, adminPassword: password.value })
    visible.value = false
  } catch (e) {
    const failure = destructiveFailure(e)
    error.value = failure.message
    if (failure.clearPassword) password.value = ''
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="title" width="560px" append-to-body class="confirm-destructive">
    <el-form label-position="top" @submit.prevent="confirm">
      <el-alert :title="description" type="error" show-icon :closable="false" />
      <div class="confirm-destructive__options"><slot /></div>
      <el-form-item v-if="command" label="將執行">
        <code class="task-preview">{{ command }}</code>
      </el-form-item>
      <el-form-item>
        <template #label>
          輸入 <code class="confirm-destructive__word">{{ word }}</code> 以確認
        </template>
        <el-input v-model="typed" :placeholder="word" autocomplete="off" aria-label="確認字" />
      </el-form-item>
      <el-form-item label="管理員密碼">
        <el-input
          v-model="password"
          type="password"
          show-password
          autocomplete="current-password"
          aria-label="管理員密碼"
        />
      </el-form-item>
      <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    </el-form>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="danger" :loading="submitting" :disabled="!canSubmit" @click="confirm">
        {{ submitLabel }}
      </el-button>
    </template>
  </el-dialog>
</template>
