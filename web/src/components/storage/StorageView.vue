<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError } from '../../api/client'
import type { Storage } from '../../api/types'
import { routeHash } from '../../composables/useHashNavigation'
import { loadStorage } from '../../domain/storage'
import FixHint from '../shared/FixHint.vue'
import EnvFileCard from './EnvFileCard.vue'
import RcloneCard from './RcloneCard.vue'
import ResticPasswordCard from './ResticPasswordCard.vue'

const storage = ref<Storage | null>(null)
const error = ref('')
const loading = ref(false)

async function load(): Promise<void> {
  loading.value = true
  try {
    storage.value = await loadStorage()
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="storage-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Storage</p>
        <h2>儲存目的地</h2>
      </div>
      <el-button :loading="loading" @click="load">重新整理</el-button>
    </div>
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <template v-if="storage">
      <el-alert
        v-if="storage.config_error"
        type="error"
        :closable="false"
        show-icon
        :title="`無法讀取全域設定：${storage.config_error}`"
      >
        <FixHint :remediation="storage.config_fix">
          <a :href="routeHash('setup')">開始首次設定</a> 或 <a :href="routeHash('editor', 'global')">用設定編輯器修正</a>
        </FixHint>
      </el-alert>
      <template v-else>
        <section class="panel">
          <p class="eyebrow">repository</p>
          <code class="repository-line">{{ storage.repository }}</code>
          <p class="muted small">
            位置在 config.yaml 的 repository 欄位，到 <a :href="routeHash('editor', 'global')">設定編輯器</a> 修改。網址中的密碼已隱藏。
          </p>
        </section>
        <ResticPasswordCard :file="storage.password_file" @changed="load" />
        <EnvFileCard :file="storage.repository_env_file" :keys="storage.env_keys" @changed="load" />
        <RcloneCard
          :file="storage.rclone_config"
          :remotes="storage.rclone_remotes"
          :version="storage.rclone_version"
          :required="storage.rclone_required"
          @changed="load"
        />
      </template>
    </template>
  </main>
</template>
