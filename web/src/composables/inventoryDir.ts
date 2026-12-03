import type { ComputedRef, InjectionKey } from 'vue'

/**
 * The service directory (relative to services_root) of the backup.yaml the
 * editor has open on the server, or null for a local draft. The inventory
 * workspace uses it to list the directory on the server.
 */
export const INVENTORY_DIR: InjectionKey<ComputedRef<string | null>> = Symbol('inventory-dir')
