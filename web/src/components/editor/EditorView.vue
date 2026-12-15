<script setup lang="ts">
import { computed, provide, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { useEditorWorkspace } from '../../composables/useEditorWorkspace'
import SavePanel from './SavePanel.vue'
import ServerFileBar from './ServerFileBar.vue'
import GlobalConfigEditor from '../global/GlobalConfigEditor.vue'
import ConsistencyActionsEditor from '../service/ConsistencyActionsEditor.vue'
import ServiceOverviewEditor from '../service/ServiceOverviewEditor.vue'
import SourcesEditor from '../service/SourcesEditor.vue'
import type { DocumentKind } from '../../domain/types'
import type { FileDoc } from '../../api/types'
import { loadFile, type FileTarget } from '../../domain/files'
import { permissionFixOf, showPermissionFix } from '../../domain/permissions'
import { SERVICE_INVENTORY, useServiceInventory } from '../../composables/useServiceInventory'
import { COMPOSE_SUMMARY, useComposeSummary } from '../../composables/useComposeSummary'
import { composeInventoryIssues } from '../../domain/inventory'
import type { EditorSection } from '../../composables/useHashNavigation'

const props = defineProps<{
  section?: string
  active: boolean
}>()

const emit = defineEmits<{
  openGuide: [section: string]
  sectionChange: [section: EditorSection]
}>()

const serverPath = ref('')
const serverDirectory = computed(() => serverPath.value.slice(0, serverPath.value.lastIndexOf('/')) || undefined)
const server = useEditorWorkspace(serverDirectory)
const local = useEditorWorkspace()
const mode = ref<'server' | 'local'>('server')
const workspace = computed(() => mode.value === 'server' ? server : local)
const document = computed(() => workspace.value.document.value)
const importError = computed(() => workspace.value.importError.value)
const importWarning = computed(() => workspace.value.importWarning.value)
const yaml = computed(() => workspace.value.yaml.value)
const source = server.source
const dirty = server.dirty
const serviceDir = computed(() => {
  const target = source.value?.target
  return mode.value === 'server' && target?.kind === 'service' ? target.dir : null
})
const inventory = useServiceInventory(serviceDir)
provide(SERVICE_INVENTORY, inventory)
provide(COMPOSE_SUMMARY, useComposeSummary(
  serviceDir,
  computed(() => document.value.kind === 'service' ? document.value.value : null),
  inventory.entries,
))

const composeIssues = computed(() => document.value.kind === 'service' && serviceDir.value
  ? composeInventoryIssues(document.value.value, serverDirectory.value ?? '', inventory.entries.value)
  : [])
const checkingCompose = computed(() => !!serviceDir.value && document.value.kind === 'service'
  && document.value.value.consistency?.mode !== 'files' && inventory.loading.value)
const issues = computed(() => [...workspace.value.issues.value, ...composeIssues.value])

function setMode(value: 'server' | 'local'): void {
  mode.value = value
  emit('sectionChange', document.value.kind === 'global' ? 'global' : activeServiceTab.value)
}

async function openServerFile(target: FileTarget, doc: FileDoc): Promise<void> {
  try {
    server.loadFromServer(target, doc)
    serverPath.value = doc.path
    emit('sectionChange', target.kind === 'global' ? 'global' : activeServiceTab.value)
    const fix = permissionFixOf(doc.compose)
    if (doc.compose && fix) {
      if (await showPermissionFix(`無法讀取 Compose 內容，目前只帶入檔名：${doc.compose.error}`, fix)) await reloadServerFile()
      return
    }
    if (doc.exists) ElMessage.success(`已開啟 ${doc.path}`)
    else if (doc.compose?.error) ElMessage.warning(`無法讀取 Compose 內容，只帶入檔名：${doc.compose.error}`)
    else ElMessage.success(`${doc.path} 尚不存在，已從${doc.compose ? ' Compose 檔案預先填好，請確認後儲存' : '預設值開始'}`)
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : String(e))
  }
}

async function reloadServerFile(): Promise<void> {
  const target = source.value?.target
  if (!target) return
  try {
    await openServerFile(target, await loadFile(target))
  } catch (e) {
    const message = e instanceof Error ? e.message : String(e)
    const fix = permissionFixOf(e)
    if (!fix) ElMessage.error(message)
    else if (await showPermissionFix(message, fix)) await reloadServerFile()
  }
}
/**
 * Another page or tab may have changed config.yaml while the editor was
 * hidden: take that over, unless it touches what the draft changed (the
 * save then reports it).
 */
async function syncGlobalConfig(): Promise<void> {
  const opened = source.value
  if (opened?.target.kind !== 'global' || !opened.exists) return
  try {
    const doc = await loadFile(opened.target)
    if (source.value?.etag !== opened.etag || !doc.exists || doc.etag === opened.etag) return
    const hadDraft = dirty.value
    if (!server.mergeFromServer(doc, true).length && hadDraft) {
      ElMessage.info('config.yaml 在別處更新過，已併入最新內容；你尚未儲存的修改仍保留。')
    }
  } catch {
    // The save checks the version again and reports the problem.
  }
}
watch(() => props.active, (active) => {
  if (active) void syncGlobalConfig()
})

const activeServiceTab = ref<Exclude<EditorSection, 'global'>>('overview')
const yamlInput = ref<HTMLInputElement>()

const guideSection = computed(() => {
  if (document.value.kind === 'global') return 'global-config'
  return {
    overview: 'manifest',
    sources: 'sources',
    actions: 'consistency',
  }[activeServiceTab.value]
})

watch(
  () => props.section,
  (section) => {
    if (section === 'global') {
      if (mode.value === 'local' && document.value.kind !== 'global') local.create('global')
      return
    }
    if (section === 'overview' || section === 'sources' || section === 'actions') {
      if (mode.value === 'local' && document.value.kind !== 'service') local.create('service')
      activeServiceTab.value = section
    }
  },
  { immediate: true },
)

function changeServiceTab(section: string | number): void {
  if (section !== 'overview' && section !== 'sources' && section !== 'actions') return
  activeServiceTab.value = section
  emit('sectionChange', section)
}

function newDocument(kind: DocumentKind): void {
  local.create(kind)
  activeServiceTab.value = 'overview'
  emit('sectionChange', kind === 'global' ? 'global' : 'overview')
}

async function importYamlFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  try {
    local.importYaml(await file.text())
    emit('sectionChange', document.value.kind === 'global' ? 'global' : 'overview')
    ElMessage.success(`已匯入 ${file.name}`)
  } catch {
    ElMessage.error('無法匯入設定檔')
  } finally {
    input.value = ''
  }
}
</script>

<template>
  <main class="editor-main">
    <section class="editor-workspace" aria-labelledby="editor-title">
      <header class="editor-workspace__header">
        <h2 id="editor-title">設定編輯器</h2>
        <div class="editor-mode" role="radiogroup" aria-label="編輯方式">
          <label>
            <input class="visually-hidden" type="radio" name="editor-mode" value="server"
              :checked="mode === 'server'" @change="setMode('server')" />
            <span>伺服器設定</span>
          </label>
          <label>
            <input class="visually-hidden" type="radio" name="editor-mode" value="local"
              :checked="mode === 'local'" @change="setMode('local')" />
            <span>本機 YAML</span>
          </label>
        </div>
      </header>

      <div class="editor-workspace__body">
        <ServerFileBar
          v-if="mode === 'server'"
          :active="active"
          :source="source"
          :dirty="dirty"
          @open="openServerFile"
          @open-guide="emit('openGuide', guideSection)"
        />

        <div v-else class="editor-local">
          <div class="editor-local__document">
            <strong><code>{{ document.kind === 'global' ? 'config.yaml' : 'backup.yaml' }}</code></strong>
            <span>本機草稿，可下載為 YAML</span>
          </div>
          <div class="editor-local__actions">
            <input
              ref="yamlInput"
              class="visually-hidden"
              type="file"
              accept=".yaml,.yml,application/yaml,text/yaml,text/plain"
              @change="importYamlFile"
            />
            <el-button @click="yamlInput?.click()">匯入 YAML</el-button>
            <el-dropdown trigger="click" @command="newDocument">
              <el-button type="primary">建立新設定</el-button>
              <template #dropdown>
                <el-dropdown-menu>
                  <el-dropdown-item command="service">服務 backup.yaml</el-dropdown-item>
                  <el-dropdown-item command="global">全域 config.yaml</el-dropdown-item>
                </el-dropdown-menu>
              </template>
            </el-dropdown>
            <el-button class="editor-guide" text @click="emit('openGuide', guideSection)">查看本頁指南</el-button>
          </div>
        </div>
      </div>
    </section>

    <template v-if="mode === 'local' || source">
      <el-alert
        v-if="importError"
        class="page-alert"
        :title="importError"
        type="error"
        :closable="false"
        show-icon
      />
      <el-alert
        v-if="importWarning"
        class="page-alert"
        :title="importWarning"
        type="warning"
        :closable="false"
        show-icon
      />

      <GlobalConfigEditor
        v-if="document.kind === 'global'"
        v-model="document.value"
        :server="mode === 'server'"
      />

      <el-tabs
        v-else
        :model-value="activeServiceTab"
        @update:model-value="changeServiceTab"
        class="service-tabs"
        stretch
      >
        <el-tab-pane label="基本資料與排程" name="overview">
          <ServiceOverviewEditor
            v-model="document.value"
            :server="!!serviceDir"
            :file-issues="composeIssues"
          />
        </el-tab-pane>
        <el-tab-pane label="備份來源與分組" name="sources">
          <SourcesEditor v-model="document.value" :service-dir="serviceDir" :inventory-root="serviceDir ? serverDirectory : undefined" />
        </el-tab-pane>
        <el-tab-pane label="模式與執行指令" name="actions">
          <ConsistencyActionsEditor v-model="document.value" :directory="serviceDir ? serverDirectory : undefined" />
        </el-tab-pane>
      </el-tabs>

      <SavePanel
        :key="mode === 'server' ? serverPath : mode"
        :merge="mode === 'server' && document.kind === 'global' ? server.mergeFromServer : undefined"
        :source="mode === 'server' ? source : null"
        @update:source="source = $event"
        :kind="document.kind"
        :yaml="yaml"
        :issues="issues"
        :checking="checkingCompose"
        :dirty="mode === 'server' && dirty"
        @reload="reloadServerFile"
      />
    </template>
  </main>
</template>
