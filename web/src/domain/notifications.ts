// Webhook notifications: the event names, levels and webhook types that
// alert.webhooks accepts (internal/alerting/webhook.go), and testing and
// saving one webhook with its write-only URL (internal/web/notifications.go).

import { apiRequest } from '../api/client'
import type { Notifications, WebhookDeleted, WebhookSaved, WebhookStatus, WebhookTestResult } from '../api/types'
import type { NotificationLevel, WebhookConfig, WebhookMethod, WebhookType } from './types'

export const NOTIFICATION_LEVELS: { value: NotificationLevel; label: string; tag: 'success' | 'warning' | 'danger' }[] = [
  { value: 'info', label: '資訊（含成功）', tag: 'success' },
  { value: 'warning', label: '警告以上', tag: 'warning' },
  { value: 'error', label: '只有錯誤', tag: 'danger' },
]

export const DEFAULT_MIN_LEVEL: NotificationLevel = 'warning'

export const NOTIFICATION_EVENTS: { name: string; level: NotificationLevel; label: string }[] = [
  { name: 'backup.success', level: 'info', label: '服務備份成功' },
  { name: 'backup.failed', level: 'error', label: '服務備份失敗' },
  { name: 'maintenance.success', level: 'info', label: '每週維護（保留規則與 prune）完成' },
  { name: 'maintenance.failed', level: 'error', label: '每週維護失敗' },
  { name: 'check.success', level: 'info', label: 'Repository 檢查通過' },
  { name: 'check.failed', level: 'error', label: 'Repository 檢查失敗' },
  { name: 'status.ok', level: 'info', label: '狀態檢查：一切正常（每 6 小時）' },
  { name: 'status.alert', level: 'warning', label: '狀態檢查：備份逾期、鎖卡住或上次執行失敗（每 6 小時）' },
  { name: 'unit.failed', level: 'error', label: 'systemd 單元失敗（附 journal）' },
]

export const WEBHOOK_TYPES: { value: WebhookType; label: string; placeholder: string; hint: string }[] = [
  {
    value: 'discord',
    label: 'Discord',
    placeholder: 'https://discord.com/api/webhooks/…',
    hint: '頻道設定 → 整合 → Webhook → 複製 Webhook 網址。',
  },
  {
    value: 'slack',
    label: 'Slack／Mattermost／Rocket.Chat',
    placeholder: 'https://hooks.slack.com/services/…',
    hint: 'Slack 的 Incoming Webhook；Mattermost、Rocket.Chat 的相容 incoming webhook 也可用。',
  },
  {
    value: 'teams',
    label: 'Microsoft Teams',
    placeholder: 'https://….logic.azure.com/workflows/…',
    hint: '在頻道用 Workflows 範本「Post to a channel when a webhook request is received」建立，傳送 Adaptive Card。',
  },
  {
    value: 'telegram',
    label: 'Telegram',
    placeholder: 'https://api.telegram.org/bot<token>/sendMessage?chat_id=<chat>',
    hint: 'Bot token 由 @BotFather 取得；網址必須帶 ?chat_id=。',
  },
  {
    value: 'ntfy',
    label: 'ntfy',
    placeholder: 'https://ntfy.sh/my-topic',
    hint: '主題網址；需要驗證時可加上 ?auth=…。',
  },
  {
    value: 'gotify',
    label: 'Gotify',
    placeholder: 'https://gotify.example.com/message?token=…',
    hint: '應用程式的 token 放在 ?token=。',
  },
  {
    value: 'generic',
    label: '通用 JSON',
    placeholder: 'https://example.com/hook',
    hint: 'POST JSON：source、host、event、level、title、message、service、time。',
  },
  {
    value: 'cloudevents',
    label: 'CloudEvents 1.0',
    placeholder: 'https://example.com/events',
    hint: 'CNCF CloudEvents 結構化 JSON（application/cloudevents+json），事件類型為 io.github.flier268.homelab-backup.<事件>。',
  },
  {
    value: 'custom',
    label: '自訂格式',
    placeholder: 'https://example.com/hook 或含 {{…}} 的網址範本',
    hint: '自訂 HTTP 方法、Content-Type 與內容範本，適用於沒有內建的服務。',
  },
]

export const CUSTOM_METHODS: WebhookMethod[] = ['POST', 'PUT', 'PATCH', 'GET']

/** The values a custom template sees as {{.name}} (internal/alerting/custom.go). */
export const TEMPLATE_FIELDS: { name: string; label: string }[] = [
  { name: 'title', label: '標題（一行）' },
  { name: 'message', label: '內容（可能多行）' },
  { name: 'event', label: '事件名稱，如 backup.failed' },
  { name: 'level', label: 'info／warning／error' },
  { name: 'host', label: 'host_id' },
  { name: 'service', label: '服務 ID（可能為空）' },
  { name: 'time', label: 'RFC 3339 時間' },
  { name: 'source', label: '固定為 homelab-backup' },
]

export const TEMPLATE_FUNCTIONS = 'json、urlquery、pathescape、truncate N、upper、lower、printf'

export const CUSTOM_BODY_EXAMPLE = `{
  "title": {{json .title}},
  "text": {{json .message}},
  "severity": "{{.level}}",
  "tags": ["{{.event}}", "{{.host}}"]
}`

export function webhookTypeLabel(type: string): string {
  return WEBHOOK_TYPES.find((t) => t.value === type)?.label ?? type
}

export function levelLabel(level: string): string {
  return NOTIFICATION_LEVELS.find((l) => l.value === level)?.label ?? level
}

export function eventLabel(name: string): string {
  return NOTIFICATION_EVENTS.find((e) => e.name === name)?.label ?? name
}

const LEVEL_ORDER: Record<NotificationLevel, number> = { info: 1, warning: 2, error: 3 }

/** The events a webhook with this level and event list receives. */
export function receivedEvents(minLevel: string | undefined, events: string[] | undefined): string[] {
  const min = LEVEL_ORDER[(minLevel ?? DEFAULT_MIN_LEVEL) as NotificationLevel] ?? LEVEL_ORDER.warning
  return NOTIFICATION_EVENTS
    .filter((e) => LEVEL_ORDER[e.level] >= min)
    .filter((e) => !events?.length || events.includes(e.name))
    .map((e) => e.name)
}

export const WEBHOOK_NAME_PATTERN = /^[A-Za-z0-9._-]{1,64}$/

/** The suggested url_file for a webhook name. */
export function defaultURLFile(name: string): string {
  return `/etc/homelab-backup/webhook-${name || 'name'}.url`
}

export function createWebhook(existing: WebhookConfig[]): WebhookConfig {
  let n = existing.length + 1
  let name = `webhook-${n}`
  while (existing.some((h) => h.name === name)) name = `webhook-${++n}`
  return { name, type: 'discord', url_file: defaultURLFile(name), min_level: DEFAULT_MIN_LEVEL }
}

export async function loadNotifications(): Promise<Notifications> {
  return apiRequest<Notifications>('/api/notifications')
}

/** What the webhook form sends: the entry, and the secrets when entered. */
export interface WebhookDraft {
  webhook: WebhookConfig
  /** Empty: keep the saved URL file. */
  url: string
  /** "Name: value" lines, stored with the URL. */
  headers: string
}

const WEBHOOKS_PATH = '/api/notifications/webhooks'

function webhookPath(name: string): string {
  return `${WEBHOOKS_PATH}/${encodeURIComponent(name)}`
}

/** Sends a test notification with a saved webhook. */
export async function testWebhook(name: string): Promise<WebhookTestResult> {
  return apiRequest<WebhookTestResult>(`${webhookPath(name)}/test`, { method: 'POST' })
}

/**
 * Sends a test notification with a webhook that is not saved; nothing is
 * written. saved names the webhook being edited, whose URL is used while
 * the draft has none.
 */
export async function testWebhookDraft(draft: WebhookDraft, saved = ''): Promise<WebhookTestResult> {
  return apiRequest<WebhookTestResult>('/api/notifications/test', {
    method: 'POST',
    body: { ...draft, webhook: webhookEntry(draft.webhook), saved },
  })
}

/**
 * Adds a webhook, or replaces the saved one. Only this webhook is sent:
 * the server leaves the rest of config.yaml as it is, and the version is
 * the webhook's own, so other edits of the file are no conflict.
 */
export async function saveWebhook(
  draft: WebhookDraft,
  saved?: { name: string; version: string },
): Promise<WebhookSaved> {
  return apiRequest<WebhookSaved>(saved ? webhookPath(saved.name) : WEBHOOKS_PATH, {
    method: saved ? 'PUT' : 'POST',
    body: { ...draft, webhook: webhookEntry(draft.webhook) },
    ...(saved ? { ifMatch: saved.version } : {}),
  })
}

export async function deleteWebhook(
  hook: { name: string; version: string },
  withURLFile: boolean,
): Promise<WebhookDeleted> {
  return apiRequest<WebhookDeleted>(`${webhookPath(hook.name)}${withURLFile ? '?url_file=1' : ''}`, {
    method: 'DELETE',
    ifMatch: hook.version,
  })
}

export const DEFAULT_HEALTHCHECKS_FILE = '/etc/homelab-backup/notify-url'

const HEALTHCHECKS_PATH = '/api/notifications/healthchecks'

/** Why this cannot be a healthchecks ping URL, or '' (as alerting.CheckHealthchecksURL). */
export function healthchecksURLProblem(raw: string): string {
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return '請輸入完整的 https 網址'
  }
  if (url.protocol !== 'https:') return 'healthchecks 網址必須使用 https'
  const hosted = url.hostname === 'hc-ping.com' || url.hostname.endsWith('.hc-ping.com')
  if (!hosted && !url.pathname.includes('/ping/')) return '這不是 healthchecks 的 ping 網址；其他服務請用「新增通知」'
  if (url.search || url.hash) return '網址不能帶 ? 參數或 #'
  return ''
}

/** Sends a log event, which keeps the check's state; '' tests the saved URL. */
export async function testHealthchecks(url: string): Promise<WebhookTestResult> {
  return apiRequest<WebhookTestResult>(`${HEALTHCHECKS_PATH}/test`, { method: 'POST', body: { url } })
}

export async function saveHealthchecks(url: string, urlFile: string, version: string): Promise<void> {
  await apiRequest(HEALTHCHECKS_PATH, { method: 'PUT', body: { url, url_file: urlFile }, ifMatch: version })
}

export async function deleteHealthchecks(
  version: string, withURLFile: boolean,
): Promise<Pick<WebhookDeleted, 'url_file_error'>> {
  return apiRequest(`${HEALTHCHECKS_PATH}${withURLFile ? '?url_file=1' : ''}`, { method: 'DELETE', ifMatch: version })
}

/** The alert.webhooks entry of a listed webhook. */
export function webhookConfig(status: WebhookStatus): WebhookConfig {
  return {
    name: status.name,
    type: status.type as WebhookType,
    url_file: status.url_file.path ?? '',
    min_level: status.min_level as NotificationLevel,
    events: [...status.events],
    enabled: status.enabled,
    ...(status.method ? { method: status.method as WebhookMethod } : {}),
    ...(status.content_type ? { content_type: status.content_type } : {}),
    ...(status.body ? { body: status.body } : {}),
  }
}

/** A name for a new webhook of this type that no other webhook has. */
export function suggestWebhookName(type: WebhookType, taken: string[]): string {
  if (!taken.includes(type)) return type
  let n = 2
  while (taken.includes(`${type}-${n}`)) n++
  return `${type}-${n}`
}

/**
 * The fields of a webhook as config.yaml holds them: without empty fields,
 * defaults (enabled: true, no events) and custom-only fields of other types.
 */
export function webhookEntry(hook: WebhookConfig): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(hook)) {
    if (value === '' || value === undefined || value === null) continue
    if (key === 'enabled' && value === true) continue
    if (key === 'events' && Array.isArray(value) && value.length === 0) continue
    if (CUSTOM_ONLY_FIELDS.includes(key as never) && hook.type !== 'custom') continue
    out[key] = value
  }
  return out
}

export const CUSTOM_ONLY_FIELDS = ['method', 'content_type', 'body'] as const
