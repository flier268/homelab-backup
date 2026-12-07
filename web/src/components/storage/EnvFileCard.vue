<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, ref } from 'vue'
import type { SecretFile } from '../../api/types'
import { formatTime } from '../../domain/format'
import { envKeyProblem, writeEnv } from '../../domain/storage'
import { secretErrorText } from './secretError'
import FixHint from '../shared/FixHint.vue'

const props = defineProps<{ file: SecretFile; keys: string[] }>()
const emit = defineEmits<{ changed: [] }>()

const key = ref('')
const value = ref('')
const saving = ref(false)
const error = ref('')
const keyProblem = computed(() => (key.value ? envKeyProblem(key.value.trim()) : ''))

async function apply(set: Record<string, string>, remove: string[]): Promise<boolean> {
  saving.value = true
  error.value = ''
  try {
    await writeEnv(set, remove, props.file.version)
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
  const k = key.value.trim()
  if (keyProblem.value || !k) return
  if (await apply({ [k]: value.value }, [])) {
    ElMessage.success(`已寫入 ${k}`)
    key.value = ''
    value.value = ''
  }
}

async function remove(k: string): Promise<void> {
  try {
    await ElMessageBox.confirm(`從 repository 環境檔移除 ${k}？`, '移除', { type: 'warning' })
  } catch {
    return
  }
  if (await apply({}, [k])) ElMessage.success(`已移除 ${k}`)
}
</script>

<template>
  <section class="panel">
    <div class="section-heading">
      <div>
        <p class="eyebrow">repository_env_file</p>
        <h3>後端憑證（環境變數）</h3>
      </div>
    </div>
    <p v-if="!file.path" class="muted small">
      config.yaml 沒有設定 repository_env_file。S3、B2 等後端需要它：到設定編輯器的全域設定填寫路徑（例如 /etc/homelab-backup/repository.env）。
    </p>
    <template v-else>
      <p class="muted small">
        {{ file.path }}
        <template v-if="file.modified_at">· 修改於 {{ formatTime(file.modified_at) }}</template>
        · 值只能寫入，網頁不會顯示
      </p>
      <el-alert v-if="file.error" :title="file.error" type="error" :closable="false" show-icon>
        <FixHint :remediation="file" />
      </el-alert>
      <el-table :data="keys.map((k) => ({ key: k }))" size="small" empty-text="還沒有任何變數">
        <el-table-column prop="key" label="變數" />
        <el-table-column label="值" width="120"><template #default>••••••</template></el-table-column>
        <el-table-column width="100">
          <template #default="{ row }">
            <el-button size="small" text type="danger" :disabled="saving" @click="remove(row.key)">移除</el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-form label-position="top" class="top-gap" @submit.prevent="add">
        <div class="inline-row">
          <el-form-item label="變數名稱" :error="keyProblem">
            <el-input v-model="key" placeholder="AWS_ACCESS_KEY_ID" />
          </el-form-item>
          <el-form-item label="值（已存在的變數會被取代）">
            <el-input v-model="value" type="password" show-password autocomplete="off" />
          </el-form-item>
        </div>
        <el-button native-type="submit" type="primary" :loading="saving" :disabled="!key || !!keyProblem">
          寫入
        </el-button>
      </el-form>
      <el-alert v-if="error" class="top-gap" :title="error" type="error" :closable="false" show-icon />
    </template>
  </section>
</template>
