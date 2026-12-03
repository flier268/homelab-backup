<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import type { FileDoc, ManifestFile } from '../../api/types'
import { listManifests, loadFile, targetLabel, type FileTarget } from '../../domain/files'
import type { ServerSource } from '../../composables/useFileSave'

const props = defineProps<{
  source: ServerSource | null
  dirty: boolean
}>()

const emit = defineEmits<{
  open: [target: FileTarget, doc: FileDoc]
}>()

const manifests = ref<ManifestFile[]>([])
const listError = ref('')
const selected = ref('global')
const loading = ref(false)

const options = computed(() => [
  { value: 'global', label: 'config.yaml（全域設定）' },
  ...manifests.value.map((m) => ({
    value: `service:${m.dir}`,
    label: `${m.dir}/backup.yaml${m.exists ? (m.service ? `（${m.service}）` : '') : '（新建）'}${m.error ? ' ⚠' : ''}`,
  })),
])

async function refresh(): Promise<void> {
  try {
    manifests.value = (await listManifests()).manifests
    listError.value = ''
  } catch (e) {
    manifests.value = []
    if (!(e instanceof ApiError && e.status === 401)) {
      listError.value = e instanceof Error ? e.message : String(e)
    }
  }
}

onMounted(refresh)

function targetOf(value: string): FileTarget {
  return value === 'global' ? { kind: 'global' } : { kind: 'service', dir: value.slice('service:'.length) }
}

async function open(): Promise<void> {
  if (props.dirty) {
    try {
      await ElMessageBox.confirm('目前的編輯尚未寫入伺服器，開啟其他檔案會捨棄這些變更。', '捨棄變更？', {
        confirmButtonText: '捨棄並開啟',
        cancelButtonText: '取消',
        type: 'warning',
      })
    } catch {
      return
    }
  }
  const target = targetOf(selected.value)
  loading.value = true
  try {
    emit('open', target, await loadFile(target))
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) {
      ElMessage.error(e instanceof Error ? e.message : String(e))
    }
  } finally {
    loading.value = false
  }
}

defineExpose({ refresh })
</script>

<template>
  <section class="panel server-file-bar">
    <div class="inline-row">
      <el-select v-model="selected" class="server-file-select" filterable aria-label="伺服器上的設定檔">
        <el-option v-for="o in options" :key="o.value" :value="o.value" :label="o.label" />
      </el-select>
      <el-button type="primary" :loading="loading" @click="open">從伺服器開啟</el-button>
      <el-button text @click="refresh">重新列出</el-button>
    </div>
    <p class="muted small">
      <template v-if="source">
        正在編輯伺服器上的 <strong>{{ targetLabel(source.target) }}</strong>
        <template v-if="!source.exists">（尚不存在，儲存後建立）</template>
        <el-tag v-if="dirty" size="small" type="warning">未儲存</el-tag>
      </template>
      <template v-else>目前是本機草稿，尚未連結伺服器上的檔案；可以下載 YAML，或先從伺服器開啟檔案再儲存。</template>
    </p>
    <el-alert v-if="listError" :title="listError" type="warning" :closable="false" show-icon />
  </section>
</template>
