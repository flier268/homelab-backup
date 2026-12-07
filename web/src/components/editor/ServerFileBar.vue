<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { FileDoc, ManifestFile } from '../../api/types'
import { listManifests, loadFile, targetLabel, type FileTarget } from '../../domain/files'
import { permissionFixOf, showPermissionFix } from '../../domain/permissions'
import type { ServerSource } from '../../composables/useFileSave'

const props = defineProps<{
  active: boolean
  source: ServerSource | null
  dirty: boolean
}>()

const emit = defineEmits<{
  open: [target: FileTarget, doc: FileDoc]
  openGuide: []
}>()

const manifests = ref<ManifestFile[]>([])
const listError = ref('')
const selected = ref(props.source?.target.kind === 'service' ? `service:${props.source.target.dir}` : 'global')
const loading = ref(false)
const listing = ref(false)

const options = computed(() => [
  { value: 'global', label: 'config.yaml（全域設定）' },
  ...manifests.value.map((m) => ({
    value: `service:${m.dir}`,
    label: `${m.dir}/backup.yaml${m.exists ? (m.service ? `（${m.service}）` : '') : '（新建）'}${m.error ? ' ⚠' : ''}`,
  })),
])

async function refresh(): Promise<void> {
  if (listing.value) return
  listing.value = true
  try {
    manifests.value = (await listManifests()).manifests
    listError.value = ''
  } catch (e) {
    manifests.value = []
    if (!(e instanceof ApiError && e.status === 401)) {
      listError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    listing.value = false
  }
}

watch(() => props.active, (active) => {
  if (active) void refresh()
}, { immediate: true })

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
  await load(targetOf(selected.value))
}

async function load(target: FileTarget): Promise<void> {
  loading.value = true
  try {
    emit('open', target, await loadFile(target))
  } catch (e) {
    loading.value = false
    if (e instanceof ApiError && e.status === 401) return
    const message = e instanceof Error ? e.message : String(e)
    const fix = permissionFixOf(e)
    if (!fix) ElMessage.error(message)
    else if (await showPermissionFix(message, fix)) await load(target)
  } finally {
    loading.value = false
  }
}

</script>

<template>
  <div class="server-file-bar">
    <div class="server-file-bar__controls">
      <el-select
        v-model="selected"
        filterable
        :loading="listing"
        aria-label="伺服器上的設定檔"
      >
        <el-option v-for="o in options" :key="o.value" :value="o.value" :label="o.label" />
      </el-select>
      <el-button type="primary" :loading="loading" @click="open">從伺服器開啟</el-button>
      <el-button :loading="listing" @click="refresh">重新列出</el-button>
    </div>
    <div class="server-file-bar__footer">
      <p class="server-file-bar__status">
        <template v-if="source">
          <span>正在編輯伺服器上的 <strong><code>{{ targetLabel(source.target) }}</code></strong></span>
          <span v-if="!source.exists">（儲存後建立）</span>
          <el-tag v-if="dirty" size="small" type="warning">未儲存</el-tag>
        </template>
        <template v-else>選擇要在伺服器上編輯的設定檔。</template>
      </p>
      <el-button v-if="source" class="editor-guide" text @click="emit('openGuide')">查看本頁指南</el-button>
    </div>
    <el-alert v-if="listError" :title="listError" type="warning" :closable="false" show-icon />
  </div>
</template>
