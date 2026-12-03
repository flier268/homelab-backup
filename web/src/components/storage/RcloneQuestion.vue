<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { RcloneWizardQuestion } from '../../api/types'
import { answerKind, answerProblem, defaultAnswer, hasDefault } from '../../domain/rcloneWizard'

const props = defineProps<{
  question: RcloneWizardQuestion
  /** rclone's complaint about the previous answer. */
  error: string
  busy: boolean
}>()
const emit = defineEmits<{ answer: [result: string] }>()

const value = ref('')
// A new question object (also the same question asked again) starts over.
watch(
  () => props.question,
  (q) => {
    value.value = defaultAnswer(q)
  },
  { immediate: true },
)

const kind = computed(() => answerKind(props.question))
const problem = computed(() => answerProblem(props.question, value.value))
const useRadio = computed(() => props.question.examples.length <= 4)

function suggestions(query: string, cb: (items: { value: string; help: string }[]) => void): void {
  const q = query.toLowerCase()
  cb(props.question.examples.filter((e) => !q || e.value.toLowerCase().includes(q) || e.help.toLowerCase().includes(q)))
}

function submit(result: string): void {
  if (!props.busy) emit('answer', result)
}
</script>

<template>
  <div class="rclone-question">
    <p class="eyebrow">
      {{ question.name }}
      <el-tag v-if="question.required" size="small" type="warning">必填</el-tag>
      <el-tag v-if="question.advanced" size="small" type="info">進階</el-tag>
    </p>
    <p v-if="question.help" class="small rclone-help">{{ question.help }}</p>
    <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    <div class="top-gap">
      <el-radio-group v-if="kind === 'bool'" v-model="value" aria-label="答案">
        <el-radio value="true">是（true）</el-radio>
        <el-radio value="false">否（false）</el-radio>
      </el-radio-group>
      <el-input
        v-else-if="kind === 'password'"
        v-model="value"
        type="password"
        show-password
        autocomplete="new-password"
        aria-label="答案"
        @keyup.enter="!problem && submit(value)"
      />
      <el-radio-group v-else-if="kind === 'choice' && useRadio" v-model="value" class="rclone-choices" aria-label="答案">
        <el-radio v-for="e in question.examples" :key="e.value" :value="e.value">
          <code>{{ e.value || '（空白）' }}</code>
          <span v-if="e.help" class="muted small"> {{ e.help }}</span>
        </el-radio>
      </el-radio-group>
      <el-select v-else-if="kind === 'choice'" v-model="value" filterable class="full-width" aria-label="答案">
        <el-option v-for="e in question.examples" :key="e.value" :value="e.value" :label="e.help ? `${e.value} — ${e.help}` : e.value" />
      </el-select>
      <el-autocomplete
        v-else-if="question.examples.length"
        v-model="value"
        class="full-width"
        :fetch-suggestions="suggestions"
        aria-label="答案"
      >
        <template #default="{ item }">
          <code>{{ item.value }}</code>
          <span v-if="item.help" class="muted small"> {{ item.help }}</span>
        </template>
      </el-autocomplete>
      <el-input v-else v-model="value" aria-label="答案" @keyup.enter="!problem && submit(value)" />
    </div>
    <p v-if="hasDefault(question)" class="muted small">預設值：<code>{{ defaultAnswer(question) }}</code></p>
    <p v-if="problem && value !== ''" class="small warning-text">{{ problem }}</p>
    <div class="top-gap">
      <el-button v-if="hasDefault(question)" :disabled="busy" @click="submit(defaultAnswer(question))">使用預設值</el-button>
      <el-button type="primary" :loading="busy" :disabled="!!problem" @click="submit(value)">下一步</el-button>
    </div>
  </div>
</template>

<style scoped>
.rclone-help {
  white-space: pre-wrap;
  max-height: 16rem;
  overflow: auto;
}
.rclone-choices {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 0.25rem;
}
.rclone-choices :deep(.el-radio) {
  height: auto;
  white-space: normal;
}
.full-width {
  width: 100%;
}
</style>
