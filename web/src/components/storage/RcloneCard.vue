<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, ref } from 'vue'
import type { RcloneRemote, SecretFile } from '../../api/types'
import { formatTime } from '../../domain/format'
import { rcloneSectionNames, writeRclone } from '../../domain/storage'
import RcloneWizardDialog from './RcloneWizardDialog.vue'
import FixHint from '../shared/FixHint.vue'
import { secretErrorText } from './secretError'

const props = defineProps<{
  file: SecretFile
  remotes: RcloneRemote[]
  version: string | null
  required: boolean
}>()
const emit = defineEmits<{ changed: [] }>()

const pasted = ref('')
const saving = ref(false)
const error = ref('')
const wizardOpen = ref(false)
const pastedNames = computed(() => rcloneSectionNames(pasted.value))
const replacing = computed(() => pastedNames.value.filter((n) => props.remotes.some((r) => r.name === n)))

async function apply(content: string, remove: string[]): Promise<boolean> {
  saving.value = true
  error.value = ''
  try {
    await writeRclone(content, remove, props.file.version)
    emit('changed')
    return true
  } catch (e) {
    error.value = secretErrorText(e)
    return false
  } finally {
    saving.value = false
  }
}

async function add(): Promise<void> {
  if (await apply(pasted.value, [])) {
    ElMessage.success(`已寫入 ${pastedNames.value.join('、')}`)
    pasted.value = ''
  }
}

async function remove(name: string): Promise<void> {
  try {
    await ElMessageBox.confirm(`從 rclone 設定移除 remote「${name}」？`, '移除', { type: 'warning' })
  } catch {
    return
  }
  if (await apply('', [name])) ElMessage.success(`已移除 ${name}`)
}
</script>

<template>
  <section class="panel">
    <div class="section-heading">
      <div>
        <p class="eyebrow">rclone_config</p>
        <h3>rclone remotes</h3>
      </div>
      <el-tag v-if="version" type="success">rclone {{ version }}</el-tag>
      <el-tag v-else :type="required ? 'danger' : 'info'">未安裝 rclone</el-tag>
    </div>
    <el-alert
      v-if="!version && required"
      type="error"
      :closable="false"
      show-icon
      title="目前的 repository 需要 rclone，但主機上找不到 rclone。請安裝：sudo apt-get install rclone"
    />
    <p v-if="!file.path" class="muted small">
      config.yaml 沒有設定 rclone_config。只有 rclone: 開頭的 repository 需要它（例如 /etc/homelab-backup/rclone/rclone.conf）。
    </p>
    <template v-else>
      <p class="muted small">
        {{ file.path }}
        <template v-if="file.modified_at">· 修改於 {{ formatTime(file.modified_at) }}</template>
        · 內容（token、密碼）不會顯示
      </p>
      <el-alert v-if="file.error" :title="file.error" type="error" :closable="false" show-icon>
        <FixHint :remediation="file" />
      </el-alert>
      <el-table :data="remotes" size="small" empty-text="還沒有任何 remote">
        <el-table-column prop="name" label="名稱" />
        <el-table-column prop="type" label="類型" />
        <el-table-column width="100">
          <template #default="{ row }">
            <el-button size="small" text type="danger" :disabled="saving" @click="remove(row.name)">移除</el-button>
          </template>
        </el-table-column>
      </el-table>
      <div class="top-gap">
        <el-button type="primary" :disabled="!version" @click="wizardOpen = true">精靈新增 remote</el-button>
        <span class="muted small"> 由 rclone 逐題詢問，OneDrive、Google Drive 等也能直接在瀏覽器登入。</span>
      </div>
      <RcloneWizardDialog v-model="wizardOpen" :version="file.version" :remotes="remotes" @changed="emit('changed')" />
      <p class="muted small top-gap">或者貼上 <code>rclone config show</code> 的輸出：</p>
      <details>
        <summary>在別台電腦用 rclone 建立 remote 再貼上</summary>
        <ol class="small">
          <li>在一台有瀏覽器、裝了 rclone 的電腦執行 <code>rclone authorize "onedrive"</code>（Google Drive 用 <code>"drive"</code>），在瀏覽器完成登入。</li>
          <li>在同一台電腦執行 <code>rclone config</code> 建立 remote；問到 token 時貼上上一步的輸出。</li>
          <li>執行 <code>rclone config show 名稱</code>，把輸出（包含 <code>[名稱]</code> 那一行）貼到下面。</li>
        </ol>
      </details>
      <el-input
        v-model="pasted"
        class="top-gap"
        type="textarea"
        :rows="6"
        placeholder="[onedrive]&#10;type = onedrive&#10;token = {...}"
        aria-label="貼上 rclone 設定"
      />
      <p v-if="replacing.length" class="small warning-text">將取代既有的 remote：{{ replacing.join('、') }}</p>
      <el-button class="top-gap" type="primary" :loading="saving" :disabled="!pastedNames.length" @click="add">
        新增或取代 {{ pastedNames.length ? pastedNames.join('、') : 'remote' }}
      </el-button>
      <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    </template>
  </section>
</template>
