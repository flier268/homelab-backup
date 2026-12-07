import { computed, inject, ref, watch, type ComputedRef, type InjectionKey, type Ref } from 'vue'
import { ApiError, apiRequest } from '../api/client'
import type { ComposeSummary } from '../api/types'
import type { ServiceManifest } from '../domain/types'

export const COMPOSE_SUMMARY: InjectionKey<ReturnType<typeof useComposeSummary>> = Symbol('compose-summary')

/**
 * What the selected Compose files of the open server manifest declare.
 * Null while unknown; rescan changes when the files should be read again.
 */
export function useComposeSummary(
  dir: ComputedRef<string | null>,
  manifest: ComputedRef<ServiceManifest | null>,
  rescan: Ref<unknown>,
) {
  const summary = ref<ComposeSummary | null>(null)
  const error = ref('')
  const path = computed(() => {
    if (!dir.value || !manifest.value || manifest.value.consistency?.mode === 'files') return ''
    const { files = ['compose.yaml'], env_file: envFile } = manifest.value.compose ?? {}
    if (!files.length) return ''
    const query = new URLSearchParams({ dir: dir.value })
    files.forEach((file) => query.append('file', file))
    if (envFile?.trim()) query.set('env_file', envFile)
    return `/api/compose?${query}`
  })

  watch([path, rescan], ([target], _previous, onCleanup) => {
    summary.value = null
    error.value = ''
    if (!target) return
    const controller = new AbortController()
    // The env file is typed one key at a time.
    const timer = window.setTimeout(async () => {
      try {
        const result = await apiRequest<ComposeSummary>(target, { signal: controller.signal })
        if (controller.signal.aborted) return
        error.value = result.error
        if (!result.error) summary.value = result
      } catch (e) {
        if (!controller.signal.aborted && !(e instanceof ApiError && e.status === 401)) {
          error.value = e instanceof Error ? e.message : String(e)
        }
      }
    }, 300)
    onCleanup(() => {
      window.clearTimeout(timer)
      controller.abort()
    })
  }, { immediate: true })

  return { summary, error }
}

export function useOpenComposeSummary() {
  const compose = inject(COMPOSE_SUMMARY, null)
  return {
    summary: computed(() => compose?.summary.value ?? null),
    error: computed(() => compose?.error.value ?? ''),
  }
}
