<script setup lang="ts">
// How to fix a failed check, shown next to its error (DEVELOPMENT.md:
// permission checks always say how to fix them). The slot is the fallback
// when the check has no suggestion.
import type { Remediation } from '../../api/types'
import { copy } from '../../domain/permissions'

defineProps<{ remediation?: Remediation | null }>()
</script>

<template>
  <div v-if="remediation?.suggested_command" class="fix-hint">
    <p>請在備份主機執行下列指令，再重新整理頁面：</p>
    <pre class="command-preview"><code>{{ remediation.suggested_command }}</code></pre>
    <el-button size="small" @click="copy(remediation.suggested_command)">複製指令</el-button>
  </div>
  <p v-else-if="remediation?.suggested_action" class="fix-hint">{{ remediation.suggested_action }}</p>
  <slot v-else />
</template>
