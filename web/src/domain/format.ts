// Display helpers for times and durations from the web API.

function pad(n: number): string {
  return String(n).padStart(2, '0')
}

/** Local "YYYY-MM-DD HH:mm"; "—" for a missing or unparsable value. */
export function formatTime(value: string | null | undefined): string {
  if (!value) return '—'
  const t = new Date(value)
  if (Number.isNaN(t.getTime())) return value
  return `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())} ${pad(t.getHours())}:${pad(t.getMinutes())}`
}

/** "3 分鐘", "5 小時", "2 天" for a number of seconds. */
export function formatSpan(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds)) return '—'
  const s = Math.max(0, Math.round(seconds))
  if (s < 60) return `${s} 秒`
  if (s < 3600) return `${Math.floor(s / 60)} 分鐘`
  if (s < 86400) return `${Math.floor(s / 3600)} 小時`
  return `${Math.floor(s / 86400)} 天`
}

/** How long ago value was, relative to now (both ISO strings). */
export function formatAgo(value: string | null | undefined, now: string): string {
  if (!value) return '—'
  const diff = (Date.parse(now) - Date.parse(value)) / 1000
  if (!Number.isFinite(diff)) return '—'
  return `${formatSpan(diff)}前`
}
