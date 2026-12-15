<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, ref, toRef, watch } from 'vue'
import type { FileDoc } from '../../api/types'
import type { DocumentKind, ValidationIssue } from '../../domain/types'
import { formatLockHolder, targetLabel } from '../../domain/files'
import { showPermissionFix } from '../../domain/permissions'
import { useFileSave, type ServerSource } from '../../composables/useFileSave'
import DiffDialog from './DiffDialog.vue'

const props = defineProps<{
  kind: DocumentKind
  yaml: string
  issues: ValidationIssue[]
  source: ServerSource | null
  dirty: boolean
  checking?: boolean
  /** Merges the server's version into the draft (config.yaml). */
  merge?: (doc: FileDoc) => string[]
}>()

const emit = defineEmits<{
  'update:source': [source: ServerSource | null]
  reload: []
}>()

// useFileSave works on a ref; the source belongs to the parent.
const sourceRef = computed({
  get: () => props.source,
  set: (value) => emit('update:source', value),
})
const { failure, saving, waiting, conflicts, save, rebase, saveWhenUnlocked, stopWaiting } = useFileSave(
  sourceRef,
  toRef(props, 'yaml'),
  { merge: props.merge },
)
const diffOpen = ref(false)
onBeforeUnmount(stopWaiting)

watch(failure, async (value) => {
  if (!value || !('fix' in value) || !value.fix) return
  const message = value.kind === 'invalid' ? value.problems[0]?.split('\n')[0] ?? value.message : value.message
  if (await showPermissionFix(message, value.fix)) await confirmSave()
})

const fileName = computed(() => (props.kind === 'global' ? 'config.yaml' : 'backup.yaml'))

async function confirmSave(): Promise<void> {
  if (props.issues.length || props.checking) {
    diffOpen.value = false
    return
  }
  if (await save()) {
    diffOpen.value = false
    ElMessage.success(`已寫入 ${targetLabel(props.source!.target)}`)
    return
  }
  diffOpen.value = false
}

async function useServerVersion(): Promise<void> {
  try {
    await rebase()
    diffOpen.value = true
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : String(e))
  }
}

async function discardDraft(): Promise<void> {
  try {
    await ElMessageBox.confirm('捨棄目前的編輯並重新載入伺服器上的版本？', '重新載入', {
      confirmButtonText: '捨棄並重新載入',
      cancelButtonText: '取消',
      type: 'warning',
    })
  } catch {
    return
  }
  failure.value = null
  emit('reload')
}

async function waitAndSave(): Promise<void> {
  if (props.issues.length || props.checking) return
  if (await saveWhenUnlocked()) ElMessage.success('鎖已釋放，設定已寫入')
}

async function copyYaml(): Promise<void> {
  try {
    await navigator.clipboard.writeText(props.yaml)
    ElMessage.success('YAML 已複製')
  } catch {
    ElMessage.warning('瀏覽器不允許剪貼簿存取，請從預覽手動複製')
  }
}

function download(): void {
  if (props.issues.length) return
  const blob = new Blob([props.yaml], { type: 'application/yaml;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const anchor = window.document.createElement('a')
  anchor.href = url
  anchor.download = fileName.value
  anchor.click()
  URL.revokeObjectURL(url)
}
</script>

<template>
  <div class="export-layout">
    <section class="panel validation-panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">VALIDATION</p>
          <h2>{{ issues.length ? `${issues.length} 個問題` : '設定格式正確' }}</h2>
        </div>
        <el-tag :type="issues.length ? 'danger' : 'success'" size="large">
          {{ issues.length ? '有待修正' : source ? '可以儲存' : '可以下載' }}
        </el-tag>
      </div>
      <el-alert
        v-if="!issues.length"
        :title="source ? '瀏覽器檢查已通過。寫入時伺服器會再檢查設定。' : '設定可下載為 YAML。'"
        type="success"
        :closable="false"
        show-icon
      />
      <el-table v-else :data="issues" size="small" max-height="360">
        <el-table-column prop="path" label="欄位" min-width="180" />
        <el-table-column prop="message" label="問題" min-width="280" />
      </el-table>

      <template v-if="failure">
        <el-alert
          v-if="failure.kind === 'stale'"
          class="top-gap"
          type="warning"
          :closable="false"
          show-icon
          title="伺服器上的檔案在你載入後被修改過（CLI、其他編輯器或另一個瀏覽器）。你的草稿仍保留著。"
        >
          <div class="button-row top-gap">
            <el-button size="small" type="primary" @click="useServerVersion">{{ merge ? '併入最新變更並比對' : '以最新版本比對後再儲存' }}</el-button>
            <el-button size="small" @click="discardDraft">捨棄草稿並重新載入</el-button>
          </div>
        </el-alert>
        <el-alert
          v-else-if="failure.kind === 'invalid'"
          class="top-gap"
          type="error"
          :closable="false"
          show-icon
          :title="`伺服器拒絕這份設定，沒有寫入任何內容：${failure.message}`"
        >
          <ul class="problem-list">
            <li v-for="problem in failure.problems" :key="problem">{{ problem }}</li>
          </ul>
        </el-alert>
        <el-alert
          v-else-if="failure.kind === 'locked'"
          class="top-gap"
          type="warning"
          :closable="false"
          show-icon
          :title="`備份、檢查或維護正在執行${formatLockHolder(failure.lock)}，現在不能寫入設定。草稿仍保留著。`"
        >
          <div class="button-row top-gap">
            <el-button v-if="!waiting" size="small" type="primary" :disabled="issues.length > 0 || checking" @click="waitAndSave">儲存於鎖釋放後</el-button>
            <template v-else>
              <span class="muted small">等待中，鎖釋放後會自動儲存…</span>
              <el-button size="small" @click="stopWaiting">取消等待</el-button>
            </template>
          </div>
        </el-alert>
        <el-alert
          v-else-if="failure.kind === 'other'"
          class="top-gap"
          type="error"
          :closable="false"
          show-icon
          :title="failure.message"
        />
      </template>
    </section>

    <section class="panel yaml-panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">YAML</p>
          <h2>輸出預覽</h2>
        </div>
        <div class="button-row">
          <el-button @click="copyYaml">複製</el-button>
          <el-button :disabled="issues.length > 0" @click="download">下載 {{ fileName }}</el-button>
          <el-button
            v-if="source"
            type="primary"
            :disabled="issues.length > 0 || checking || waiting"
            :loading="saving"
            @click="diffOpen = true"
          >
            儲存到伺服器
          </el-button>
        </div>
      </div>
      <el-input :model-value="yaml" type="textarea" :rows="24" readonly />
    </section>

    <DiffDialog
      v-if="source"
      v-model="diffOpen"
      :title="`寫入 ${targetLabel(source.target)}`"
      :before="source.content"
      :after="yaml"
      :conflicts="conflicts"
      :saving="saving"
      @confirm="confirmSave"
    />
  </div>
</template>
