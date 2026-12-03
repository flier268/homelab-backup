<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError, apiRequest } from '../../api/client'
import type { Dashboard, FileDoc, Storage } from '../../api/types'
import { loadFile } from '../../domain/files'
import {
  credentialsReady,
  currentStep,
  SETUP_STEPS,
  stepIndex,
  type SetupFacts,
  type SetupStep,
} from '../../domain/setup'
import { loadStorage } from '../../domain/storage'
import ConfigStep from './ConfigStep.vue'
import FinishSteps from './FinishSteps.vue'
import RepositoryStep from './RepositoryStep.vue'
import SecretsStep from './SecretsStep.vue'

const config = ref<FileDoc | null>(null)
const storage = ref<Storage | null>(null)
const dashboard = ref<Dashboard | null>(null)
const repositoryReady = ref<boolean | null>(null)
const error = ref('')
const loading = ref(false)
/** The step the user opened; null follows the progress. */
const chosen = ref<SetupStep | null>(null)

const facts = computed<SetupFacts | null>(() => {
  if (!config.value) return null
  const d = dashboard.value
  return {
    configExists: config.value.exists && !config.value.is_example,
    configError: storage.value?.config_error ?? d?.config_error ?? null,
    passwordExists: storage.value?.password_file.exists ?? false,
    credentialsReady: storage.value ? credentialsReady(storage.value) : false,
    repositoryReady: repositoryReady.value,
    services: d?.services.length ?? 0,
    anySuccess: d?.services.some((s) => s.last_success_at !== null) ?? false,
    timerEnabled: d?.units.find((u) => u.unit === 'homelab-backup.timer')?.unit_file_state === 'enabled',
  }
})
const progress = computed(() => (facts.value ? currentStep(facts.value) : 'config'))
const step = computed(() => chosen.value ?? progress.value)

async function load(): Promise<void> {
  loading.value = true
  try {
    const [c, s, d] = await Promise.all([
      loadFile({ kind: 'global' }),
      loadStorage(),
      apiRequest<Dashboard>('/api/dashboard', { poll: true }),
    ])
    config.value = c
    storage.value = s
    dashboard.value = d
    error.value = ''
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

async function advance(): Promise<void> {
  chosen.value = null
  await load()
}

function open(s: SetupStep): void {
  // Only steps up to the current progress can be opened.
  if (stepIndex(s) <= stepIndex(progress.value)) chosen.value = s
}

onMounted(load)
</script>

<template>
  <main class="setup-view">
    <div class="view-heading">
      <div>
        <p class="eyebrow">Setup</p>
        <h2>首次設定</h2>
      </div>
      <el-button :loading="loading" @click="advance">重新整理</el-button>
    </div>
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <template v-if="facts">
      <el-steps :active="stepIndex(progress)" finish-status="success" align-center class="setup-steps">
        <el-step
          v-for="s in SETUP_STEPS"
          :key="s.step"
          :title="s.title"
          :class="{ 'setup-step--current': s.step === step }"
          @click="open(s.step)"
        />
      </el-steps>
      <ConfigStep
        v-if="step === 'config'"
        :config-exists="facts.configExists"
        :config-error="facts.configError"
        :etag="config?.etag ?? 'absent'"
        :is-example="config?.is_example === true"
        @done="advance"
      />
      <SecretsStep
        v-else-if="step === 'secrets' && storage"
        :storage="storage"
        :credentials-ready="facts.credentialsReady"
        @changed="load"
        @done="advance"
      />
      <RepositoryStep
        v-else-if="step === 'repository'"
        :repository="storage?.repository ?? null"
        @ready="repositoryReady = true; advance()"
      />
      <FinishSteps
        v-else
        :step="step"
        :services="dashboard?.services.map((s) => s.service) ?? []"
        @changed="advance"
      />
    </template>
  </main>
</template>
