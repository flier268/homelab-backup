<script setup lang="ts">
import { computed } from 'vue'
import type { GlobalConfig } from '../../domain/types'
import { GLOBAL_PATH_DEFAULTS as D } from '../../domain/defaults'

const model = defineModel<GlobalConfig>({ required: true })
model.value.rclone ??= {}
model.value.check ??= {}

const rclone = computed(() => model.value.rclone!)
const check = computed(() => model.value.check!)
</script>

<template>
  <div class="editor-stack">
    <el-alert
      title="全域設定控制備份儲存庫與工作目錄；受保護的 backup.yaml 會授權其中宣告的確切 path 與 volume。"
      type="info"
      :closable="false"
      show-icon
    />

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">IDENTITY</p>
          <h2>主機與服務位置</h2>
        </div>
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="Host ID">
            <el-input v-model="model.host_id" placeholder="server-a" />
          </el-form-item>
          <el-form-item label="服務根目錄">
            <el-input v-model="model.services_root" :placeholder="`預設 ${D.services_root}`" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">STORAGE</p>
          <h2>備份目的地</h2>
        </div>
      </div>
      <el-form label-position="top">
        <el-form-item label="Repository">
          <el-input
            v-model="model.repository"
            placeholder="/mnt/backup/restic/server-a"
          />
          <div class="field-help">
            任何 restic repository：本機路徑、<code>sftp:user@host:/path</code>、
            <code>rest:https://host:8000/</code>、<code>s3:</code>、<code>b2:</code>，
            或 <code>rclone:remote:path</code>。
          </div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="Restic 密碼檔">
            <el-input v-model="model.password_file" :placeholder="`預設 ${D.password_file}`" />
          </el-form-item>
          <el-form-item label="Backend 憑證檔（選填）">
            <el-input
              v-model="model.repository_env_file"
              placeholder="s3／b2 等：/etc/homelab-backup/repository.env"
            />
          </el-form-item>
          <el-form-item label="rclone 設定檔（rclone: 才需要）">
            <el-input
              v-model="model.rclone_config"
              placeholder="/etc/homelab-backup/rclone/rclone.conf"
            />
          </el-form-item>
          <el-form-item label="rclone 頻寬限制">
            <el-input
              v-model="rclone.bwlimit"
              placeholder="例如 10M；空白表示不限制"
            />
          </el-form-item>
          <el-form-item label="Repository check 抽樣">
            <el-input v-model="check.read_data_subset" placeholder="5%" />
          </el-form-item>
        </div>
      </el-form>
    </section>

    <section class="panel">
      <div class="section-heading">
        <div>
          <p class="eyebrow">RUNTIME</p>
          <h2>執行時目錄</h2>
          <p class="field-help">留空表示使用預設值。</p>
        </div>
      </div>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="Staging root">
            <el-input v-model="model.staging_root" :placeholder="`預設 ${D.staging_root}`" />
          </el-form-item>
          <el-form-item label="Restore root">
            <el-input v-model="model.restore_root" :placeholder="`預設 ${D.restore_root}`" />
          </el-form-item>
          <el-form-item label="State root">
            <el-input v-model="model.state_root" :placeholder="`預設 ${D.state_root}`" />
          </el-form-item>
          <el-form-item label="Cache root">
            <el-input v-model="model.cache_root" :placeholder="`預設 ${D.cache_root}`" />
          </el-form-item>
          <el-form-item label="Lock file">
            <el-input v-model="model.lock_file" :placeholder="`預設 ${D.lock_file}`" />
          </el-form-item>
          <el-form-item label="Volume helper image">
            <el-input v-model="model.volume_helper_image" :placeholder="`預設 ${D.volume_helper_image}`" />
          </el-form-item>
          <el-form-item label="容器引擎指令">
            <el-input v-model="model.docker_command" placeholder="預設 docker" />
          </el-form-item>
        </div>
      </el-form>
    </section>
  </div>
</template>
