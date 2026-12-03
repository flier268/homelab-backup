<script setup lang="ts">
import { ref } from 'vue'
import type { TaskInfo, TaskKind } from '../../api/types'
import { routeHash } from '../../composables/useHashNavigation'
import { REPO_TEST_UNINITIALISED, runTask, statusTag } from '../../domain/tasks'
import { secretErrorText } from '../storage/secretError'

defineProps<{ repository: string | null }>()
const emit = defineEmits<{ ready: [] }>()

const task = ref<TaskInfo | null>(null)
const running = ref(false)
const error = ref('')
const uninitialised = ref(false)
const initialised = ref(false)

async function run(kind: TaskKind): Promise<TaskInfo | null> {
  running.value = true
  error.value = ''
  try {
    return await runTask({ kind }, (info) => {
      task.value = info
    })
  } catch (e) {
    error.value = secretErrorText(e)
    return null
  } finally {
    running.value = false
  }
}

async function test(): Promise<void> {
  uninitialised.value = false
  const info = await run('repo-test')
  if (!info) return
  if (info.exit_code === 0) emit('ready')
  else if (info.exit_code === REPO_TEST_UNINITIALISED) uninitialised.value = true
}

async function init(): Promise<void> {
  const info = await run('repo-init')
  if (info?.exit_code === 0) {
    initialised.value = true
    uninitialised.value = false
    await test()
  }
}
</script>

<template>
  <section class="panel">
    <h3>測試連線</h3>
    <p class="muted small">
      執行 <code>backupctl repo test</code>：確認 <code>{{ repository }}</code> 連得上、密碼正確且已初始化。
    </p>
    <el-button type="primary" :loading="running" @click="test">測試連線</el-button>
    <div v-if="task" class="top-gap small">
      <el-tag :type="statusTag(task.status).type">{{ statusTag(task.status).text }}</el-tag>
      <span class="muted"> {{ task.argv.join(' ') }}<template v-if="task.exit_code !== null">（exit {{ task.exit_code }}）</template></span>
      · <a :href="routeHash('tasks', task.id)">查看輸出</a>
    </div>
    <el-alert
      v-if="uninitialised"
      class="top-gap"
      type="warning"
      :closable="false"
      show-icon
      title="連得上，但這個位置還沒有 restic repository。如果這是新的備份位置，請初始化；如果應該已有舊備份，請檢查路徑。"
    >
      <el-button class="top-gap" type="primary" size="small" :loading="running" @click="init">初始化 repository</el-button>
    </el-alert>
    <el-alert
      v-else-if="task && !running && task.exit_code !== 0 && !initialised"
      class="top-gap"
      type="error"
      :closable="false"
      show-icon
      title="連線失敗：請查看輸出，確認位置、密碼與憑證後再試。"
    />
    <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
  </section>
</template>
