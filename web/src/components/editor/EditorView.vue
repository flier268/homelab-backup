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
import { INVENTORY_DIR } from '../../composables/inventoryDir'
import type { EditorSection } from '../../composables/useHashNavigation'

const props = defineProps<{
  section?: string
}>()

const emit = defineEmits<{
  openGuide: [section: string]
  sectionChange: [section: EditorSection]
}>()

const {
  document, importError, importWarning, issues, yaml, source, dirty,
  create, importYaml, loadFromServer,
} = useEditorWorkspace()

// The service directory of the open backup.yaml, for "scan on the server".
provide(INVENTORY_DIR, computed(() => {
  const target = source.value?.target
  return target?.kind === 'service' ? target.dir : null
}))

function openServerFile(target: FileTarget, doc: FileDoc): void {
  try {
    loadFromServer(target, doc)
    activeServiceTab.value = 'overview'
    emit('sectionChange', target.kind === 'global' ? 'global' : 'overview')
    ElMessage.success(doc.exists ? `已開啟 ${doc.path}` : `${doc.path} 尚不存在，已從預設值開始`)
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : String(e))
  }
}

async function reloadServerFile(): Promise<void> {
  const target = source.value?.target
  if (!target) return
  try {
    openServerFile(target, await loadFile(target))
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : String(e))
  }
}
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
      if (document.value.kind !== 'global') create('global')
      return
    }
    if (section === 'overview' || section === 'sources' || section === 'actions') {
      if (document.value.kind !== 'service') create('service')
      activeServiceTab.value = section
    }
  },
  { immediate: true },
)

watch(activeServiceTab, (section) => emit('sectionChange', section))

function newDocument(kind: DocumentKind): void {
  create(kind)
  activeServiceTab.value = 'overview'
  emit('sectionChange', kind === 'global' ? 'global' : 'overview')
}

async function importYamlFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  try {
    importYaml(await file.text())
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
    <div class="editor-toolbar">
      <div>
        <strong>{{ document.kind === 'global' ? '全域 config.yaml' : '服務 backup.yaml' }}</strong>
        <span>從伺服器開啟、編輯後寫回；也可以只下載 YAML</span>
      </div>
      <div class="header-actions">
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
      </div>
    </div>

    <section class="hero">
      <div>
        <el-tag effect="dark" round>VERSION 1</el-tag>
        <h2>把複雜的備份規則，整理成可驗證的設定。</h2>
        <p>
          從服務檔案清單分組、選擇一致性策略、安排生命週期命令，
          最後輸出可交給 backupctl 的 YAML。
        </p>
      </div>
      <div class="document-switch">
        <button
          type="button"
          :class="{ active: document.kind === 'service' }"
          @click="newDocument('service')"
        >
          <span>服務設定</span>
          <small>backup.yaml</small>
        </button>
        <button
          type="button"
          :class="{ active: document.kind === 'global' }"
          @click="newDocument('global')"
        >
          <span>全域設定</span>
          <small>config.yaml</small>
        </button>
      </div>
    </section>

    <ServerFileBar :source="source" :dirty="dirty" @open="openServerFile" />

    <div class="context-guide-bar">
      <span>需要欄位規則、風險與完整範例？</span>
      <el-button type="primary" text @click="emit('openGuide', guideSection)">
        查看本頁指南
      </el-button>
    </div>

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
    />

    <el-tabs
      v-else
      v-model="activeServiceTab"
      class="service-tabs"
      stretch
    >
      <el-tab-pane label="基本資料與排程" name="overview">
        <ServiceOverviewEditor v-model="document.value" />
      </el-tab-pane>
      <el-tab-pane label="備份來源與分組" name="sources">
        <SourcesEditor v-model="document.value" />
      </el-tab-pane>
      <el-tab-pane label="模式與執行指令" name="actions">
        <ConsistencyActionsEditor v-model="document.value" />
      </el-tab-pane>
    </el-tabs>

    <SavePanel
      v-model:source="source"
      :kind="document.kind"
      :yaml="yaml"
      :issues="issues"
      :dirty="dirty"
      @reload="reloadServerFile"
    />
  </main>
</template>
