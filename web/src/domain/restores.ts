// Downloaded restores (GET /api/restores) and unit journals
// (GET /api/units/{unit}/log).

import { ApiError, apiRequest } from '../api/client'
import type { DownloadedRestore, ManifestReview, RestoreList, UnitLog } from '../api/types'

export function loadRestores(send: typeof apiRequest = apiRequest): Promise<RestoreList> {
  return send<RestoreList>('/api/restores')
}

/** Reads, without changing anything, r's _meta/backup.yaml for review. */
export function loadManifestReview(r: DownloadedRestore, send: typeof apiRequest = apiRequest): Promise<ManifestReview> {
  return send<ManifestReview>(
    `/api/restores/${encodeURIComponent(r.service)}/${encodeURIComponent(r.id)}/manifest`,
    { poll: false },
  )
}

/** The restore-clean target of r. */
export function restoreTarget(r: DownloadedRestore): string {
  return `${r.service}/${r.id}`
}

export interface RestoreGroup {
  service: string
  restores: DownloadedRestore[]
}

/** Restores by service (services sorted by name), newest first in each. */
export function groupRestores(list: DownloadedRestore[]): RestoreGroup[] {
  const groups = new Map<string, DownloadedRestore[]>()
  for (const r of list) {
    const group = groups.get(r.service) ?? []
    group.push(r)
    groups.set(r.service, group)
  }
  return [...groups.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([service, restores]) => ({ service, restores: [...restores].sort((a, b) => b.id.localeCompare(a.id)) }))
}

export const LOG_LINE_CHOICES = [200, 500, 2000] as const

/** A user-requested read of unit's journal (not a background poll). */
export function loadUnitLog(unit: string, lines: number, send: typeof apiRequest = apiRequest): Promise<UnitLog> {
  return send<UnitLog>(`/api/units/${encodeURIComponent(unit)}/log?lines=${lines}`, { poll: false })
}

export function unitLogError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 401) return ''
    if (e.status === 404) return '不是可查看紀錄的單元'
    if (e.status === 503) return `無法讀取 journal：${e.message}`
    return e.message
  }
  return e instanceof Error ? e.message : String(e)
}
