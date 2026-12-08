export type DocumentKind = 'global' | 'service'
export type ConsistencyMode = 'stop' | 'hooks' | 'external' | 'live' | 'snapshot' | 'files'
export type ActionOperation = 'backup' | 'restore'
export type ActionPhase = 'before' | 'after' | 'finally' | 'on_success' | 'on_failure'
export type InventoryEntryType = 'file' | 'directory' | 'symlink'
export type SelectionState = 'unassigned' | 'include' | 'exclude'

export interface GlobalConfig {
  version: 1
  host_id: string
  repository: string
  // Optional paths; backupctl uses GLOBAL_PATH_DEFAULTS when omitted.
  services_root?: string
  password_file?: string
  staging_root?: string
  restore_root?: string
  state_root?: string
  cache_root?: string
  lock_file?: string
  volume_helper_image?: string
  docker_command?: string
  // Only for rclone: repositories.
  rclone_config?: string
  // Backend credentials (KEY=VALUE lines) for s3, b2, azure, gs, swift.
  repository_env_file?: string
  rclone?: { bwlimit?: string }
  check?: { read_data_subset?: string }
  alert?: AlertConfig
}

export type WebhookType =
  | 'discord' | 'slack' | 'teams' | 'telegram' | 'ntfy' | 'gotify' | 'generic' | 'cloudevents' | 'custom'
export type WebhookMethod = 'POST' | 'PUT' | 'PATCH' | 'GET'
export type NotificationLevel = 'info' | 'warning' | 'error'

/** One alert.webhooks entry; its URL lives in the private url_file. */
export interface WebhookConfig {
  name: string
  type: WebhookType
  url_file: string
  /** Default warning. */
  min_level?: NotificationLevel
  /** Empty or omitted: every event at or above min_level. */
  events?: string[]
  /** Default true. */
  enabled?: boolean
  /** type custom only: default POST. */
  method?: WebhookMethod
  /** type custom only: default application/json. */
  content_type?: string
  /** type custom only: a Go text/template; empty sends the generic JSON. */
  body?: string
}

export interface AlertConfig {
  max_success_age?: string
  max_lock_age?: string
  notify_url_file?: string
  webhooks?: WebhookConfig[]
}

export interface ScheduleConfig {
  cron: string
  enabled?: boolean
  retry_after?: string
  max_lateness?: string
}

export interface RetentionConfig {
  keep_last?: number
  keep_hourly?: number
  keep_daily?: number
  keep_weekly?: number
  keep_monthly?: number
  keep_yearly?: number
}

export interface ComposeConfig {
  files: string[]
  env_file?: string
}

export interface ConsistencyConfig {
  mode: ConsistencyMode
  timeout?: number
  before?: string[]
  after?: string[]
}

export interface ActionDefinition {
  name: string
  command?: string[]
  script?: string
  timeout?: number
  required?: boolean
  run_as: string
  /** actions.backup only: skip the action when a named container is not running. */
  skip_if_not_running?: string | string[]
}

export type OperationActions = Partial<Record<ActionPhase, ActionDefinition[]>>

export type ActionsConfig = Partial<Record<ActionOperation, OperationActions>>

export interface PathSource {
  id: string
  path: string
  required?: boolean
  include?: string[]
  exclude?: string[]
}

export interface VolumeSource {
  id: string
  name?: string
  compose_volume?: string
  required?: boolean
  exclude?: string[]
}

export interface SourcesConfig {
  paths: PathSource[]
  volumes: VolumeSource[]
}

export interface ServiceManifest {
  version: 1
  service: string
  name?: string
  enabled?: boolean
  schedule: ScheduleConfig
  retention: RetentionConfig
  compose?: ComposeConfig
  consistency?: ConsistencyConfig
  actions?: ActionsConfig
  sources?: SourcesConfig
}

export interface InventoryHeader {
  format: 'homelab-backup-inventory'
  version: 1
  root: '.'
}

export interface InventoryEntry {
  path: string
  type: InventoryEntryType
}

export interface SourceGroup {
  key: string
  id: string
  root: string
  required: boolean
  /** Rules not represented by individual items in the current inventory. */
  include?: string[]
  exclude?: string[]
  wholeRoot?: boolean
}

export interface InventoryChoice {
  state: SelectionState
  groupKey?: string
}

export interface ValidationIssue {
  path: string
  message: string
}

export type EditorDocument =
  | { kind: 'global'; value: GlobalConfig }
  | { kind: 'service'; value: ServiceManifest }
