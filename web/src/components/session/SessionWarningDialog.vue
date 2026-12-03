<script setup lang="ts">
import { computed } from 'vue'
import type { SessionWarning } from '../../composables/useSession'

const props = defineProps<{ warning: SessionWarning | null }>()
const emit = defineEmits<{ extend: []; logout: [] }>()

const visible = computed(() => props.warning !== null)
</script>

<template>
  <el-dialog
    :model-value="visible"
    title="即將自動登出"
    width="420px"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :show-close="false"
    append-to-body
  >
    <p v-if="warning" class="session-warning-text">
      將於 {{ warning.seconds }} 秒後自動登出。
      <template v-if="warning.reason === 'absolute'">已達登入的最長有效時間，請重新登入。</template>
    </p>
    <template #footer>
      <el-button @click="emit('logout')">登出</el-button>
      <el-button v-if="warning?.reason === 'idle'" type="primary" @click="emit('extend')">繼續使用</el-button>
    </template>
  </el-dialog>
</template>
