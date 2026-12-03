<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { callbackProblem } from '../../domain/rcloneWizard'

const props = defineProps<{
  loginUrl: string
  callbackUrl: string
  backend: string
  busy: boolean
}>()
const emit = defineEmits<{ callback: [url: string] }>()

const url = ref('')
// A new login link: the old address belongs to the old login.
watch(
  () => props.loginUrl,
  () => {
    url.value = ''
  },
)
const problem = computed(() => callbackProblem(url.value, props.callbackUrl))

function submit(): void {
  if (!props.busy && !problem.value) emit('callback', url.value)
}
</script>

<template>
  <div class="rclone-login">
    <p class="eyebrow">登入 {{ backend }}</p>
    <ol class="small rclone-login-steps">
      <li>
        開啟
        <a :href="loginUrl" target="_blank" rel="noopener noreferrer">登入連結</a>
        ，用要備份到的帳號登入並同意授權。
      </li>
      <li>
        登入完成後，瀏覽器會跳到 <code>{{ callbackUrl }}</code> 開頭的位址並顯示無法連線——這是正常的。
        請從網址列複製<strong>完整位址</strong>，貼到下面。
      </li>
      <li>按「完成登入」，伺服器會用這個位址向 {{ backend }} 取得 token。</li>
    </ol>
    <el-input
      v-model="url"
      :placeholder="`${callbackUrl}?state=…&code=…`"
      aria-label="登入後的完整位址"
      @keyup.enter="submit"
    />
    <p v-if="url && problem" class="small warning-text">{{ problem }}</p>
    <el-button class="top-gap" type="primary" :loading="busy" :disabled="!!problem" @click="submit">完成登入</el-button>
  </div>
</template>

<style scoped>
.rclone-login-steps li + li {
  margin-top: 0.4rem;
}
</style>
