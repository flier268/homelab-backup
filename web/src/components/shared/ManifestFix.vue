<script setup lang="ts">
import type { ManifestRemediation } from '../../api/types'

defineProps<{ remediation: ManifestRemediation }>()
</script>

<template>
  <div v-if="remediation.suggested_command">
    <p>請在備份主機執行下列指令，再重新整理頁面。</p>
    <pre class="command-preview"><code>{{ remediation.suggested_command }}</code></pre>
  </div>
  <p v-else-if="remediation.suggested_action">{{ remediation.suggested_action }}</p>
  <slot v-else />
</template>
