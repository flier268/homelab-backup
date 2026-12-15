<script setup lang="ts">
import { computed } from 'vue'
import { hasComments, lineDiff } from '../../domain/files'

const props = defineProps<{
  modelValue: boolean
  title: string
  before: string
  after: string
  saving?: boolean
  /** Fields changed both here and on the server since the draft was opened. */
  conflicts?: string[]
}>()

const emit = defineEmits<{
  'update:modelValue': [open: boolean]
  confirm: []
}>()

const lines = computed(() => lineDiff(props.before, props.after))
const changed = computed(() => lines.value.some((l) => l.type !== 'same'))
const dropsComments = computed(() => hasComments(props.before))
const marks = { same: ' ', add: '+', remove: '-' } as const
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="title"
    width="min(900px, 94vw)"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <el-alert
      v-if="dropsComments"
      class="page-alert"
      type="warning"
      :closable="false"
      show-icon
      title="伺服器上的檔案有註解。表單會重新產生整份 YAML，儲存後這些註解會消失（紅色行）。舊版本會保留為 .bak 檔。"
    />
    <el-alert
      v-if="conflicts?.length"
      class="page-alert"
      type="warning"
      :closable="false"
      show-icon
      :title="`這些欄位在伺服器上也被改過，目前保留你的值，請確認：${conflicts.join('、')}`"
    />
    <p v-if="!changed" class="muted">內容與伺服器上的版本相同。</p>
    <div v-else class="diff-view" role="region" aria-label="差異">
      <code
        v-for="(line, index) in lines"
        :key="index"
        :class="`diff-${line.type}`"
      >{{ marks[line.type] }} {{ line.text }}</code>
    </div>
    <template #footer>
      <el-button @click="emit('update:modelValue', false)">取消</el-button>
      <el-button type="primary" :loading="saving" :disabled="!changed" @click="emit('confirm')">
        寫入伺服器
      </el-button>
    </template>
  </el-dialog>
</template>
