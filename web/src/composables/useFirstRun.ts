import { apiRequest } from '../api/client'
import type { FileDoc } from '../api/types'

/**
 * Whether this host has no config.yaml of its own yet: none, or still the
 * example "install" wrote (the first-run wizard should open). Errors count
 * as "no": the dashboard reports them.
 */
export async function needsSetup(request: typeof apiRequest = apiRequest): Promise<boolean> {
  try {
    const config = await request<FileDoc>('/api/config')
    return !config.exists || config.is_example === true
  } catch {
    return false
  }
}
