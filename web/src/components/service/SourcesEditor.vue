<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { useOpenComposeSummary } from '../../composables/useComposeSummary'
import { useStableObjectKey } from '../../composables/useStableObjectKey'
import type {
  PathSource,
  ServiceManifest,
  VolumeSource,
} from '../../domain/types'
import { composeSources, missingComposeSources, skippedText } from '../../domain/compose'
import { includeRawFiles, isDumped } from '../../domain/databases'
import { composeControlFiles, pathsOverlap, servicePath } from '../../domain/validation'
import StringListEditor from '../shared/StringListEditor.vue'
import InventoryWorkspace from './InventoryWorkspace.vue'

const props = defineProps<{ serviceDir?: string | null; inventoryRoot?: string }>()
const model = defineModel<ServiceManifest>({ required: true })
const { summary: compose } = useOpenComposeSummary()
// A path outside the service directory is settled once a source covers it.
// So is the raw data of a database the actions dump.
const skipped = computed(() => (compose.value?.skipped ?? []).filter((item) => !compose.value!.databases
  .some((database) => database.service === item.database && isDumped(model.value, database))).filter((item) => item.reason !== 'outside'
  || !model.value.sources?.paths.some((source) => source.path
    && pathsOverlap(servicePath(source.path, props.inventoryRoot ?? ''), servicePath(item.value, props.inventoryRoot ?? '')))))
const suggested = computed(() => compose.value ? composeSources(model.value, compose.value) : null)
const inventoryOpen = ref(false)
const sourceKey = useStableObjectKey('source')
const controls = computed(() => [
  'backup.yaml',
  ...composeControlFiles(model.value).map(({ file }) => file),
])

function sources() {
  model.value.sources ??= { paths: [], volumes: [] }
  return model.value.sources
}

function addFromCompose(): void {
  if (!compose.value) return
  const included = includeRawFiles(model.value, compose.value, props.inventoryRoot ?? '')
  const added = missingComposeSources(model.value, compose.value, props.inventoryRoot ?? '')
  sources().paths.push(...added.paths)
  sources().volumes.push(...added.volumes)
  const count = added.paths.length + added.volumes.length + included
  ElMessage.success(count ? `已加入或更新 ${count} 個來源` : 'Compose 使用的來源都已加入')
}

function suggestPaths(_query: string, done: (items: { value: string }[]) => void): void {
  done((suggested.value?.paths ?? []).map(({ path }) => ({ value: path })))
}

function suggestVolumes(external: boolean, done: (items: { value: string }[]) => void): void {
  done((suggested.value?.volumes ?? []).filter((volume) => !!volume.name === external)
    .map((volume) => ({ value: volume.name ?? volume.key })))
}

function addPath(): void {
  const ordinal = sources().paths.length + 1
  sources().paths.push({ id: `path-${ordinal}`, path: 'data', required: true })
}

function addVolume(): void {
  const ordinal = sources().volumes.length + 1
  sources().volumes.push({
    id: `volume-${ordinal}`,
    compose_volume: '',
    required: true,
  })
}

function setVolumeMode(source: VolumeSource, mode: 'compose' | 'name'): void {
  if (mode === 'compose') {
    delete source.name
    source.compose_volume = ''
  } else {
    delete source.compose_volume
    source.name = ''
  }
}

function setOptionalList(
  source: PathSource | VolumeSource,
  key: 'include' | 'exclude',
  value: string[],
): void {
  if (value.length) {
    if (key === 'include' && 'path' in source) source.include = value
    else source.exclude = value
    return
  }
  if (key === 'include' && 'path' in source) delete source.include
  else delete source.exclude
}

function applyInventory(pathSources: PathSource[]): void {
  sources().paths = pathSources
  inventoryOpen.value = false
}
</script>

<template>
  <div class="editor-stack">
    <el-alert
      title="backup.yaml 會自動保存到 snapshot 的 _meta/backup.yaml，不需要加入 path source。"
      type="success"
      :closable="false"
      show-icon
    />

    <el-alert
      v-if="skipped.length"
      title="Compose 中有未自動帶入的項目"
      type="warning"
      :closable="false"
      show-icon
    >
      <div v-for="item in skipped" :key="`${item.reason}:${item.value}`">{{ skippedText(item) }}</div>
    </el-alert>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">PATH SOURCES</p>
          <h2>檔案與目錄</h2>
        </div>
        <div class="button-row">
          <el-button
            v-if="serviceDir && model.consistency?.mode !== 'files'"
            :disabled="!compose"
            @click="addFromCompose"
          >從 Compose 加入缺少的來源</el-button>
          <el-button @click="inventoryOpen = true">{{ serviceDir ? '從伺服器檔案建立' : '從檔案清單分組' }}</el-button>
          <el-button type="primary" @click="addPath">新增 Path</el-button>
        </div>
      </div>
      <el-empty
        v-if="!model.sources?.paths.length"
        description="尚未加入 path source"
      />
      <div
        v-for="(source, index) in model.sources?.paths"
        :key="sourceKey(source)"
        class="source-card"
      >
        <div class="source-card__header">
          <strong>Path {{ index + 1 }}</strong>
          <el-button type="danger" text @click="sources().paths.splice(index, 1)">
            刪除
          </el-button>
        </div>
        <div class="form-grid">
          <el-form-item label="Source ID">
            <el-input v-model="source.id" />
          </el-form-item>
          <el-form-item label="來源路徑">
            <el-autocomplete
              v-model="source.path"
              :fetch-suggestions="suggestPaths"
              placeholder="./data"
            />
          </el-form-item>
        </div>
        <el-checkbox v-model="source.required">來源不存在時中止備份</el-checkbox>
        <div class="source-lists">
          <el-form-item label="Include 白名單">
            <StringListEditor
              :model-value="source.include ?? []"
              placeholder="world/**"
              @update:model-value="setOptionalList(source, 'include', $event)"
            />
          </el-form-item>
          <el-form-item label="Exclude（優先）">
            <StringListEditor
              :model-value="source.exclude ?? []"
              placeholder="cache/**"
              @update:model-value="setOptionalList(source, 'exclude', $event)"
            />
          </el-form-item>
        </div>
      </div>
    </section>

    <section
      v-if="model.consistency?.mode !== 'files'"
      class="panel"
    >
      <div class="section-heading">
        <div>
          <p class="eyebrow">DOCKER VOLUMES</p>
          <h2>Named volumes</h2>
        </div>
        <el-button type="primary" @click="addVolume">新增 Volume</el-button>
      </div>
      <p class="section-copy">
        Compose volume 填頂層邏輯 key；外部 volume 才填 Docker 實際名稱。匿名 volume 無法安全宣告。
      </p>
      <el-empty
        v-if="!model.sources?.volumes.length"
        description="尚未加入 Docker volume"
      />
      <div
        v-for="(source, index) in model.sources?.volumes"
        :key="sourceKey(source)"
        class="source-card"
      >
        <div class="source-card__header">
          <strong>Volume {{ index + 1 }}</strong>
          <el-button type="danger" text @click="sources().volumes.splice(index, 1)">
            刪除
          </el-button>
        </div>
        <div class="form-grid">
          <el-form-item label="Source ID">
            <el-input v-model="source.id" />
          </el-form-item>
          <el-form-item label="Volume 類型">
            <el-radio-group
              :model-value="source.name !== undefined ? 'name' : 'compose'"
              @update:model-value="setVolumeMode(source, $event)"
            >
              <el-radio-button value="compose">Compose key</el-radio-button>
              <el-radio-button value="name">外部名稱</el-radio-button>
            </el-radio-group>
          </el-form-item>
          <el-form-item
            :label="source.name !== undefined ? 'Docker volume 名稱' : 'Compose volume key'"
          >
            <el-autocomplete
              v-if="source.name !== undefined"
              v-model="source.name"
              :fetch-suggestions="(_query: string, done: (items: { value: string }[]) => void) => suggestVolumes(true, done)"
              placeholder="company_shared_data"
            />
            <el-autocomplete
              v-else
              v-model="source.compose_volume"
              :fetch-suggestions="(_query: string, done: (items: { value: string }[]) => void) => suggestVolumes(false, done)"
              placeholder="db-data"
            />
          </el-form-item>
        </div>
        <el-checkbox v-model="source.required">Volume 不存在時中止備份</el-checkbox>
        <el-form-item label="Exclude">
          <StringListEditor
            :model-value="source.exclude ?? []"
            placeholder="cache/**"
            @update:model-value="setOptionalList(source, 'exclude', $event)"
          />
        </el-form-item>
      </div>
    </section>

    <el-drawer
      v-model="inventoryOpen"
      :title="serviceDir ? '從伺服器檔案建立來源群組' : '從檔案清單建立來源群組'"
      size="min(1100px, 96vw)"
    >
      <InventoryWorkspace
        v-if="inventoryOpen"
        :key="serviceDir ?? 'local'"
        :server="!!serviceDir"
        :directory="inventoryRoot"
        :sources="model.sources?.paths ?? []"
        :controls="controls"
        :reserved-ids="model.sources?.volumes.map((volume) => volume.id) ?? []"
        @apply="applyInventory"
      />
    </el-drawer>
  </div>
</template>
