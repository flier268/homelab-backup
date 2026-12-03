<script setup lang="ts">
// The confirmation of a destructive task: the identity (skipped while the
// session's confirmation window lives), then the word to type. The task is
// sent without the administrator password: the window authorizes it. When
// the server says the window has passed (reauth_required) the dialog asks
// for the identity again and sends the task once confirmed.
import { computed, ref, watch } from 'vue'
import { useReauthGate } from '../../composables/useReauthGate'
import { confirmMatches, destructiveFailure, type Confirmation } from '../../domain/destructive'
import ReauthStep from '../settings/ReauthStep.vue'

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
const error = ref('')
const submitting = ref(false)

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})
const gate = useReauthGate(visible)
/** The task was refused for want of a confirmation: send it once confirmed. */
const resend = ref(false)
const matches = computed(() => confirmMatches(typed.value, props.word))
const canSubmit = computed(() => matches.value && !submitting.value)

function reset(): void {
  typed.value = ''
  error.value = ''
  resend.value = false
}

watch(visible, reset)

async function confirm(): Promise<void> {
  if (!canSubmit.value) return
  submitting.value = true
  error.value = ''
  try {
    await props.submit({ confirm: typed.value })
    visible.value = false
  } catch (e) {
    if (gate.expiredBy(e)) {
      resend.value = true
      return
    }
    error.value = destructiveFailure(e)
  } finally {
    submitting.value = false
  }
}

/** The identity was confirmed: the word next, or the refused task again. */
function confirmed(): void {
  gate.confirm()
  if (!resend.value) return
  resend.value = false
  void confirm()
}
</script>

<template>
  <el-dialog v-model="visible" :title="title" width="560px" append-to-body class="confirm-destructive">
    <ReauthStep
      v-if="!gate.confirmed.value"
      :key="gate.round.value"
      :notice="gate.notice.value"
      @confirmed="confirmed"
      @cancel="visible = false"
    >
      {{ resend ? '確認身分後立即執行。' : '執行前請先確認身分（5 分鐘內不再詢問）。' }}
    </ReauthStep>
    <el-form v-else label-position="top" @submit.prevent="confirm">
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
      <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    </el-form>
    <template v-if="gate.confirmed.value" #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="danger" :loading="submitting" :disabled="!canSubmit" @click="confirm">
        {{ submitLabel }}
      </el-button>
    </template>
  </el-dialog>
</template>
