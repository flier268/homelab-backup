<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useOpenServiceInventory } from '../../composables/useServiceInventory'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  buildPathSources,
  groupPathSources,
  inventoryPath,
  relativeToRoot,
  INVENTORY_COMMAND,
  parseInventory,
} from '../../domain/inventory'
import type {
  InventoryChoice,
  InventoryEntry,
  PathSource,
  SourceGroup,
} from '../../domain/types'

const props = defineProps<{
  server: boolean
  directory?: string
  sources: PathSource[]
  controls: string[]
  reservedIds: string[]
}>()

const emit = defineEmits<{
  apply: [sources: PathSource[]]
}>()

interface TreeNode extends InventoryEntry {
  label: string
  children?: TreeNode[]
}

const inventoryText = ref('')
const entries = ref<InventoryEntry[]>([])
const groups = ref<SourceGroup[]>([])
const choices = ref<Record<string, InventoryChoice>>(Object.create(null))
const parseError = ref('')
const fileInput = ref<HTMLInputElement>()
const { entries: serverEntries, error: serverError, loading: scanning, refresh } = useOpenServiceInventory()
const hasListing = ref(false)
const baseline = ref('')
const assignment = computed(() => JSON.stringify([groups.value, choices.value]))

function loadListing(listing: InventoryEntry[]): void {
  // Reopening the drawer projects the current manifest, including any
  // edits made directly in the Path sources form.
  const projected = groupPathSources(props.sources, listing, props.directory)
  entries.value = listing
  groups.value = projected.groups
  choices.value = projected.choices
  hasListing.value = true
  baseline.value = assignment.value
}

watch(serverEntries, (listing) => {
  if (props.server && listing) loadListing(listing)
}, { immediate: true })

async function scanServer(): Promise<void> {
  if (hasListing.value && assignment.value !== baseline.value) {
    try {
      await ElMessageBox.confirm('重新掃描會以目前的 Path sources 重建分組。要捨棄尚未套用的分組變更嗎？', '重新掃描', {
        confirmButtonText: '捨棄並重新掃描',
        cancelButtonText: '取消',
      })
    } catch {
      return
    }
  }
  await refresh?.()
}

function createTree(items: InventoryEntry[]): TreeNode[] {
  const nodes = new Map<string, TreeNode>()
  const roots: TreeNode[] = []
  items.forEach((entry) => {
    nodes.set(entry.path, { ...entry, label: entry.path.split('/').at(-1) ?? entry.path })
  })
  items.forEach((entry) => {
    const node = nodes.get(entry.path)!
    const separator = entry.path.lastIndexOf('/')
    const parentPath = separator === -1 ? '' : entry.path.slice(0, separator)
    const parent = nodes.get(parentPath)
    if (parent) {
      parent.children ??= []
      parent.children.push(node)
    } else roots.push(node)
  })
  return roots
}

const tree = computed(() => createTree(entries.value))

async function copyCommand(): Promise<void> {
  try {
    await navigator.clipboard.writeText(INVENTORY_COMMAND)
    ElMessage.success('清單命令已複製')
  } catch {
    ElMessage.warning('瀏覽器不允許剪貼簿存取，請手動選取命令')
  }
}

function parse(): void {
  parseError.value = ''
  try {
    loadListing(parseInventory(inventoryText.value))
    ElMessage.success(`已載入 ${entries.value.length} 個項目`)
  } catch (error) {
    parseError.value = error instanceof Error ? error.message : String(error)
  }
}

async function importFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  inventoryText.value = await file.text()
  parse()
  input.value = ''
}

function addGroup(): void {
  const used = new Set([...groups.value.map((group) => group.id), ...props.reservedIds])
  let ordinal = 1
  while (used.has(`data-${ordinal}`)) ordinal += 1
  groups.value.push({
    key: crypto.randomUUID(),
    id: `data-${ordinal}`,
    root: '.',
    required: true,
  })
}

function removeGroup(key: string): void {
  groups.value = groups.value.filter((group) => group.key !== key)
  Object.values(choices.value).forEach((choice) => {
    if (choice.groupKey === key) {
      choice.groupKey = undefined
      choice.state = 'unassigned'
    }
  })
}

function compatibleGroups(path: string): SourceGroup[] {
  return groups.value.filter((group) => relativeToRoot(path, inventoryPath(group.root, props.directory ?? '')) !== null)
}

function updateChoice(path: string, state: InventoryChoice['state']): void {
  const possible = compatibleGroups(path)
  const currentGroup = choices.value[path]?.groupKey
  const groupKey = state === 'unassigned' ? undefined
    : possible.find((group) => group.key === currentGroup)?.key
      ?? (possible.length === 1 ? possible[0].key : undefined)
  choices.value[path] = { state, groupKey }
}

function apply(): void {
  if (!groups.value.length || !hasListing.value) return
  if (groups.value.some((group) => !group.root.trim())) {
    ElMessage.warning('請填寫來源 root；服務目錄本身可用 . 表示')
    return
  }
  const invalid = Object.entries(choices.value).some(([path, choice]) =>
    choice.state !== 'unassigned' && !compatibleGroups(path).some((group) => group.key === choice.groupKey))
  if (invalid) {
    ElMessage.warning('每個備份或排除項目都必須指定涵蓋該路徑的來源群組')
    return
  }
  try {
    emit('apply', buildPathSources(groups.value, entries.value, choices.value, {
      controls: props.controls,
      reservedIds: props.reservedIds,
      directory: props.directory,
    }))
    ElMessage.success('已將分組套用至 path sources')
  } catch (e) {
    ElMessage.warning(e instanceof Error ? e.message : String(e))
  }
}
</script>

<template>
  <div class="inventory-workspace">
    <el-alert
      title="清單只包含路徑與類型，不會讀取或上傳檔案內容。命令不跟隨 symlink。"
      type="info"
      :closable="false"
      show-icon
    />

    <div v-if="server" class="command-card">
      <div class="command-card__heading">
        <div>
          <strong>1. 伺服器上的服務檔案</strong>
          <p v-if="hasListing">已載入 {{ entries.length }} 個項目。</p>
        </div>
        <el-button :loading="scanning" @click="scanServer">在伺服器掃描</el-button>
      </div>
      <el-alert v-if="serverError" :title="serverError" type="error" :closable="false" show-icon />
    </div>

    <div v-else class="command-card">
      <div class="command-card__heading">
        <div>
          <strong>1. 匯入服務目錄清單</strong>
          <p>在服務目錄執行以下指令，再貼上輸出或選取清單檔。</p>
        </div>
        <div class="button-row">
          <el-button plain @click="copyCommand">複製命令</el-button>
          <input
            ref="fileInput"
            class="visually-hidden"
            type="file"
            accept=".jsonl,.txt,application/json,text/plain"
            @change="importFile"
          />
          <el-button @click="fileInput?.click()">選取清單檔</el-button>
        </div>
      </div>
      <pre>{{ INVENTORY_COMMAND }}</pre>
      <el-input v-model="inventoryText" type="textarea" :rows="5" placeholder="貼上 backupctl inventory 的輸出" />
      <el-button class="top-gap" type="primary" @click="parse">解析清單</el-button>
      <el-alert v-if="parseError" :title="parseError" type="error" :closable="false" show-icon />
    </div>

    <div>
      <div class="subheading">
        <strong>2. 來源群組</strong>
        <el-button type="primary" plain @click="addGroup">新增群組</el-button>
      </div>
      <el-empty v-if="!groups.length" description="尚未建立群組" :image-size="64" />
      <div v-for="group in groups" :key="group.key" class="group-card">
        <div class="form-grid form-grid--compact">
          <el-form-item label="Source ID">
            <el-input v-model="group.id" />
          </el-form-item>
          <el-form-item label="來源 root">
            <el-input v-model="group.root" placeholder="data" />
          </el-form-item>
        </div>
        <div class="inline-row inline-row--between">
          <el-checkbox v-model="group.required">必要來源</el-checkbox>
          <el-button type="danger" text @click="removeGroup(group.key)">刪除群組</el-button>
        </div>
      </div>
    </div>

    <div class="tree-card">
      <div class="subheading">
        <div>
          <strong>3. 指定備份、排除或不納入</strong>
          <p v-if="!groups.length">請先新增來源群組。</p>
          <p v-else>排除優先。backup.yaml 會自動保存在每份快照；選取 Compose 控制檔時會建立精確檔案來源。</p>
        </div>
        <el-button type="primary" :disabled="!groups.length || !hasListing" @click="apply">套用至來源</el-button>
      </div>
      <el-tree
        :data="tree"
        node-key="path"
        default-expand-all
        :expand-on-click-node="false"
      >
        <template #default="{ data }">
          <div class="tree-node">
            <span class="tree-node__label">
              <el-tag size="small" effect="plain">{{ data.type }}</el-tag>
              {{ data.label }}
            </span>
            <el-tag v-if="data.path === 'backup.yaml'" size="small" type="info">自動備份</el-tag>
            <span v-else class="tree-node__controls" @click.stop>
              <el-select
                :model-value="choices[data.path]?.state ?? 'unassigned'"
                size="small"
                :disabled="!compatibleGroups(data.path).length"
                @update:model-value="updateChoice(data.path, $event)"
              >
                <el-option label="未納入" value="unassigned" />
                <el-option label="備份" value="include" />
                <el-option label="排除" value="exclude" />
              </el-select>
              <el-select
                v-if="choices[data.path] && choices[data.path].state !== 'unassigned'"
                v-model="choices[data.path].groupKey"
                size="small"
                placeholder="選擇群組"
              >
                <el-option
                  v-for="group in compatibleGroups(data.path)"
                  :key="group.key"
                  :label="group.id"
                  :value="group.key"
                />
              </el-select>
            </span>
          </div>
        </template>
      </el-tree>
    </div>
  </div>
</template>
