<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { LOG_LINE_CHOICES, loadUnitLog, unitLogError } from '../../domain/restores'

const props = defineProps<{ modelValue: boolean; unit: string; label?: string }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const lines = ref<number>(LOG_LINE_CHOICES[0])
const log = ref('')
const loaded = ref(false)
const loading = ref(false)
const error = ref('')

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

async function load(): Promise<void> {
  if (!props.unit) return
  loading.value = true
  error.value = ''
  try {
    log.value = (await loadUnitLog(props.unit, lines.value)).log
    loaded.value = true
  } catch (e) {
    error.value = unitLogError(e)
  } finally {
    loading.value = false
  }
}

watch([visible, () => props.unit], ([open]) => {
  if (!open) return
  log.value = ''
  loaded.value = false
  void load()
}, { immediate: true })
watch(lines, () => {
  if (visible.value) void load()
})
</script>

<template>
  <el-dialog v-model="visible" :title="`紀錄：${label ?? unit}`" width="900px" append-to-body>
    <div class="inline-row unit-log-toolbar">
      <code>{{ unit }}</code>
      <el-select v-model="lines" aria-label="行數" style="width: 140px">
        <el-option v-for="n in LOG_LINE_CHOICES" :key="n" :label="`最後 ${n} 行`" :value="n" />
      </el-select>
      <el-button :loading="loading" @click="load">重新整理</el-button>
    </div>
    <p v-if="unit.endsWith('.timer')" class="muted small">計時器的紀錄就是它所觸發服務的 journal。</p>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <pre v-loading="loading" class="task-log unit-log">{{ loaded ? log || '（沒有紀錄）' : '' }}</pre>
  </el-dialog>
</template>
