// The schedule page: a manifest's schedule block and the cron preview.

import { parse } from 'yaml'
import { apiRequest } from '../api/client'
import type { CronPreview, FileDoc, ScheduleEdit } from '../api/types'

function text(value: unknown): string {
  return typeof value === 'string' ? value : value == null ? '' : String(value)
}

/** The schedule of a backup.yaml's text (defaults when it has none). */
export function scheduleOf(content: string): ScheduleEdit {
  let doc: unknown
  try {
    doc = parse(content)
  } catch {
    doc = null
  }
  const schedule = (doc && typeof doc === 'object' ? (doc as Record<string, unknown>).schedule : null) as
    | Record<string, unknown>
    | null
    | undefined
  if (!schedule || typeof schedule !== 'object') {
    return { cron: '', enabled: true, retry_after: '', max_lateness: '' }
  }
  return {
    cron: text(schedule.cron),
    enabled: schedule.enabled !== false,
    retry_after: text(schedule.retry_after),
    max_lateness: text(schedule.max_lateness),
  }
}

export function sameSchedule(a: ScheduleEdit, b: ScheduleEdit): boolean {
  return a.cron === b.cron && a.enabled === b.enabled && a.retry_after === b.retry_after && a.max_lateness === b.max_lateness
}

// The same rule as validation.ts (schedule.ParseDuration).
const DURATION = /^[1-9]\d*[mhdw]$/

/** Problems the browser can see before the server validates. */
export function scheduleProblems(s: ScheduleEdit): string[] {
  const out: string[] = []
  if (s.enabled && !s.cron.trim()) out.push('啟用排程時必須填寫 cron。')
  if (s.cron.trim() && s.cron.trim().split(/\s+/).length !== 5) out.push('cron 必須是 5 個欄位：分 時 日 月 星期。')
  if (s.retry_after && !DURATION.test(s.retry_after)) out.push('retry_after 格式如 30m、2h、1d、1w。')
  if (s.max_lateness && !DURATION.test(s.max_lateness)) out.push('max_lateness 格式如 30m、2h、1d、1w。')
  return out
}

export async function previewCron(cron: string): Promise<CronPreview> {
  return apiRequest<CronPreview>('/api/schedule/preview', { method: 'POST', body: { cron } })
}

export async function saveSchedule(dir: string, schedule: ScheduleEdit, etag: string) {
  return apiRequest<FileDoc>(
    `/api/manifest/schedule?dir=${encodeURIComponent(dir)}`,
    { method: 'PUT', body: schedule, ifMatch: etag },
  )
}

/** Calls fn with the latest arguments once calls stop for ms. */
export function debounce<A extends unknown[]>(fn: (...args: A) => void, ms: number) {
  let handle: ReturnType<typeof setTimeout> | undefined
  const call = (...args: A): void => {
    if (handle !== undefined) clearTimeout(handle)
    handle = setTimeout(() => {
      handle = undefined
      fn(...args)
    }, ms)
  }
  call.cancel = (): void => {
    if (handle !== undefined) clearTimeout(handle)
    handle = undefined
  }
  return call
}
