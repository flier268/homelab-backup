<script setup lang="ts">
import { CUSTOM_BODY_EXAMPLE, CUSTOM_METHODS, TEMPLATE_FIELDS, TEMPLATE_FUNCTIONS } from '../../domain/notifications'
import type { WebhookConfig } from '../../domain/types'

/** The method, content type and body template of a custom webhook. */
const hook = defineModel<WebhookConfig>({ required: true })

function fieldTag(name: string): string {
  return '{{.' + name + '}}'
}

function useExample(): void {
  hook.value.body = CUSTOM_BODY_EXAMPLE
  hook.value.content_type ||= 'application/json'
}
</script>

<template>
  <div>
    <div class="form-grid">
      <el-form-item label="HTTP 方法">
        <el-select :model-value="hook.method ?? 'POST'" @update:model-value="hook.method = $event">
          <el-option v-for="m in CUSTOM_METHODS" :key="m" :label="m" :value="m" />
        </el-select>
      </el-form-item>
      <el-form-item v-if="hook.method !== 'GET'" label="Content-Type">
        <el-input v-model="hook.content_type" placeholder="預設 application/json" />
      </el-form-item>
    </div>
    <el-form-item v-if="hook.method !== 'GET'" label="內容範本（Go template；留空則送通用 JSON）">
      <el-input
        v-model="hook.body"
        type="textarea"
        :autosize="{ minRows: 4, maxRows: 14 }"
        class="mono-input"
        placeholder="{&quot;text&quot;: {{json .title}}}"
      />
    </el-form-item>
    <div class="field-help">
      <p>
        可用欄位：
        <code v-for="f in TEMPLATE_FIELDS" :key="f.name" :title="f.label" class="template-field">{{ fieldTag(f.name) }}</code>
      </p>
      <p>
        函式：{{ TEMPLATE_FUNCTIONS }}。JSON 內的字串請用 <code v-pre>{{json .message}}</code>（會自動加引號與跳脫）；
        GET 或網址中的值請在網址範本用 <code v-pre>{{urlquery .title}}</code>、<code v-pre>{{pathescape .title}}</code>。
        需要 token 的標頭（如 Authorization）請填在通知頁的「HTTP 標頭」，不要放在這裡。
      </p>
      <el-button v-if="hook.method !== 'GET'" size="small" text type="primary" @click="useExample">
        填入範例
      </el-button>
    </div>
  </div>
</template>
