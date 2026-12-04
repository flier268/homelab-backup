import { computed, inject, ref, watch, type ComputedRef, type InjectionKey } from 'vue'
import { ApiError, apiText } from '../api/client'
import { parseInventory } from '../domain/inventory'
import type { InventoryEntry } from '../domain/types'

export const SERVICE_INVENTORY: InjectionKey<ReturnType<typeof useServiceInventory>> = Symbol('service-inventory')

export function useServiceInventory(dir: ComputedRef<string | null>) {
  const entries = ref<InventoryEntry[] | null>(null)
  const error = ref('')
  const loading = ref(false)
  let request: AbortController | undefined

  async function refresh(): Promise<void> {
    request?.abort()
    const target = dir.value
    if (!target) return
    const controller = new AbortController()
    request = controller
    error.value = ''
    loading.value = true
    try {
      const listing = await apiText(`/api/inventory?dir=${encodeURIComponent(target)}`, { signal: controller.signal })
      if (!controller.signal.aborted) entries.value = parseInventory(listing)
    } catch (e) {
      if (!controller.signal.aborted && !(e instanceof ApiError && e.status === 401)) {
        error.value = e instanceof Error ? e.message : String(e)
      }
    } finally {
      if (!controller.signal.aborted) loading.value = false
    }
  }

  watch(dir, (_dir, _previous, onCleanup) => {
    entries.value = null
    error.value = ''
    loading.value = false
    void refresh()
    onCleanup(() => request?.abort())
  }, { immediate: true, flush: 'sync' })

  return { entries, loading, error, refresh }
}

export function useOpenServiceInventory() {
  const inventory = inject(SERVICE_INVENTORY, null)
  return {
    entries: computed(() => inventory?.entries.value ?? null),
    loading: computed(() => inventory?.loading.value ?? false),
    error: computed(() => inventory?.error.value ?? ''),
    refresh: inventory?.refresh,
  }
}
