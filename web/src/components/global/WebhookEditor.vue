<script setup lang="ts">
import { computed } from 'vue'
import type { WebhookConfig } from '../../domain/types'
import {
  DEFAULT_MIN_LEVEL,
  defaultURLFile,
  NOTIFICATION_EVENTS,
  NOTIFICATION_LEVELS,
  WEBHOOK_TYPES,
} from '../../domain/notifications'
import CustomWebhookFields from '../notifications/CustomWebhookFields.vue'

// One webhook of a local config.yaml draft. Webhooks on the server are
// edited on the notifications page, which can also test them.
const hook = defineModel<WebhookConfig>({ required: true })
const emit = defineEmits<{ remove: [] }>()

const hint = computed(() => WEBHOOK_TYPES.find((t) => t.value === hook.value.type)?.hint ?? '')

/** Keeps the suggested url_file in step with the name until it is edited. */
function rename(name: string): void {
  if (hook.value.url_file === defaultURLFile(hook.value.name)) hook.value.url_file = defaultURLFile(name)
  hook.value.name = name
}
</script>

<template>
  <div class="webhook-editor">
    <el-form label-position="top">
      <div class="form-grid">
        <el-form-item label="名稱">
          <el-input :model-value="hook.name" placeholder="ops-discord" @update:model-value="rename" />
        </el-form-item>
        <el-form-item label="類型">
          <el-select v-model="hook.type">
            <el-option v-for="t in WEBHOOK_TYPES" :key="t.value" :label="t.label" :value="t.value" />
          </el-select>
        </el-form-item>
        <el-form-item label="URL 檔（root 擁有、0600）">
          <el-input v-model="hook.url_file" :placeholder="defaultURLFile(hook.name)" />
        </el-form-item>
        <el-form-item label="最低等級">
          <el-select :model-value="hook.min_level ?? DEFAULT_MIN_LEVEL" @update:model-value="hook.min_level = $event">
            <el-option v-for="l in NOTIFICATION_LEVELS" :key="l.value" :label="l.label" :value="l.value" />
          </el-select>
        </el-form-item>
      </div>
      <el-form-item label="只通知這些事件（留空＝所有達到最低等級的事件）">
        <el-select
          :model-value="hook.events ?? []"
          multiple
          clearable
          placeholder="全部事件"
          @update:model-value="hook.events = $event"
        >
          <el-option
            v-for="e in NOTIFICATION_EVENTS"
            :key="e.name"
            :label="`${e.label}（${e.name}）`"
            :value="e.name"
          />
        </el-select>
      </el-form-item>
      <p class="field-help">{{ hint }}</p>

      <CustomWebhookFields v-if="hook.type === 'custom'" v-model="hook" />

      <div class="button-row top-gap">
        <el-switch
          :model-value="hook.enabled !== false"
          active-text="啟用"
          @update:model-value="hook.enabled = Boolean($event)"
        />
        <el-button type="danger" plain size="small" @click="emit('remove')">移除</el-button>
      </div>
    </el-form>
  </div>
</template>
