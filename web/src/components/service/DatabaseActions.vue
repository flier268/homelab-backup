<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { useOpenComposeSummary } from '../../composables/useComposeSummary'
import { addDatabaseActions, databaseTitle, hasDatabaseAction, isSupported } from '../../domain/databases'
import type { ServiceManifest } from '../../domain/types'

const props = defineProps<{ directory?: string }>()
const model = defineModel<ServiceManifest>({ required: true })
const { summary } = useOpenComposeSummary()
const databases = computed(() => summary.value?.databases ?? [])
const names = (items: typeof databases.value) => items.map(databaseTitle).join('、')
const ready = computed(() => databases.value.filter((item) => hasDatabaseAction(model.value, item)))
const missing = computed(() => databases.value.filter((item) => isSupported(item) && !hasDatabaseAction(model.value, item)))
const unsupported = computed(() => databases.value.filter((item) => !isSupported(item)))

function add(): void {
  if (!summary.value) return
  const added = addDatabaseActions(model.value, summary.value, props.directory ?? '')
  ElMessage.success(`已加入 ${names(added)} 的腳本，請確認 Actions 與備份來源後儲存`)
}
</script>

<template>
  <el-alert v-if="ready.length" type="success" :closable="false" show-icon
    :title="`已有資料庫腳本：${names(ready)}`">
    腳本內含 Compose 檔名；之後若變更 Compose files 或環境檔，請刪除這些 Actions 再重新加入。正式使用前請先測試一次還原。
  </el-alert>
  <el-alert v-if="missing.length" type="warning" :closable="false" show-icon
    :title="`尚無資料庫腳本：${names(missing)}`">
    <p>加入後會備份 dump，並從來源移除資料庫的原始資料檔（Redis／Valkey 除外）。若曾刪除腳本且不打算重新加入，請在「備份來源與分組」按「從 Compose 加入缺少的來源」，恢復備份原始資料檔。</p>
    <el-button size="small" @click="add">加入資料庫備份還原腳本</el-button>
  </el-alert>
  <el-alert v-if="unsupported.length" type="warning" :closable="false" show-icon
    :title="`無法自動產生資料庫腳本：${names(unsupported)}`">
    請自行加入 dump／還原 Actions，或改用 Stop 模式；Live 直接複製的資料庫檔案可能無法還原。
  </el-alert>
</template>
