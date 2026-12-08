// The field names and values config.yaml and backup.yaml accept. Go tests
// (TestWebSchemaKeysMatch in internal/config and internal/manifest) compare
// each list with backupctl's own, and the checks at the end of this file fail
// the type check when types.ts does not declare the same fields.
import type {
  ActionDefinition, ActionOperation, ActionPhase, AlertConfig, ComposeConfig, ConsistencyConfig,
  ConsistencyMode, GlobalConfig, PathSource, RetentionConfig, ScheduleConfig, ServiceManifest,
  SourcesConfig, VolumeSource, WebhookConfig, WebhookType,
} from './types'

export const GLOBAL_FIELDS = [
  'version', 'host_id', 'services_root', 'repository', 'password_file',
  'rclone_config', 'staging_root', 'restore_root', 'cache_root',
  'volume_helper_image', 'docker_command', 'state_root', 'lock_file',
  'repository_env_file', 'rclone', 'check', 'alert',
] as const
export const RCLONE_FIELDS = ['bwlimit'] as const
export const CHECK_FIELDS = ['read_data_subset'] as const
export const ALERT_FIELDS = ['max_success_age', 'max_lock_age', 'notify_url_file', 'webhooks'] as const
export const WEBHOOK_FIELDS = [
  'name', 'type', 'url_file', 'min_level', 'events', 'enabled', 'method', 'content_type', 'body',
] as const
export const WEBHOOK_TYPE_VALUES = [
  'discord', 'slack', 'teams', 'telegram', 'ntfy', 'gotify', 'generic', 'cloudevents', 'custom',
] as const

export const SERVICE_FIELDS = [
  'version', 'service', 'name', 'enabled', 'schedule', 'retention',
  'compose', 'consistency', 'actions', 'sources',
] as const
export const SCHEDULE_FIELDS = ['cron', 'retry_after', 'max_lateness', 'enabled'] as const
export const RETENTION_FIELDS = [
  'keep_last', 'keep_hourly', 'keep_daily', 'keep_weekly', 'keep_monthly', 'keep_yearly',
] as const
export const COMPOSE_FIELDS = ['files', 'env_file'] as const
export const CONSISTENCY_FIELDS = ['mode', 'timeout', 'before', 'after'] as const
export const CONSISTENCY_MODES = ['stop', 'hooks', 'external', 'live', 'snapshot', 'files'] as const
export const ACTION_OPERATIONS = ['backup', 'restore'] as const
export const ACTION_PHASES = ['before', 'after', 'finally', 'on_success', 'on_failure'] as const
export const ACTION_FIELDS = [
  'name', 'command', 'script', 'timeout', 'required', 'run_as', 'skip_if_not_running',
] as const
export const SOURCES_FIELDS = ['paths', 'volumes'] as const
export const PATH_SOURCE_FIELDS = ['id', 'path', 'required', 'include', 'exclude'] as const
export const VOLUME_SOURCE_FIELDS = ['id', 'name', 'compose_volume', 'required', 'exclude'] as const

// Retired fields old files may still carry: accepted, then dropped.
export const RETIRED_GLOBAL_FIELDS = ['trusted_data_roots'] as const
export const RETIRED_ALERT_FIELDS = ['renotify_after'] as const
export const RETIRED_SERVICE_FIELDS = ['create_snapshot_if_unchanged'] as const

type Same<List extends readonly string[], Names> =
  [List[number]] extends [Names] ? ([Names] extends [List[number]] ? true : never) : never

// One entry per list, in the order above.
true satisfies Same<typeof GLOBAL_FIELDS, keyof GlobalConfig>
true satisfies Same<typeof RCLONE_FIELDS, keyof NonNullable<GlobalConfig['rclone']>>
true satisfies Same<typeof CHECK_FIELDS, keyof NonNullable<GlobalConfig['check']>>
true satisfies Same<typeof ALERT_FIELDS, keyof AlertConfig>
true satisfies Same<typeof WEBHOOK_FIELDS, keyof WebhookConfig>
true satisfies Same<typeof WEBHOOK_TYPE_VALUES, WebhookType>
true satisfies Same<typeof SERVICE_FIELDS, keyof ServiceManifest>
true satisfies Same<typeof SCHEDULE_FIELDS, keyof ScheduleConfig>
true satisfies Same<typeof RETENTION_FIELDS, keyof RetentionConfig>
true satisfies Same<typeof COMPOSE_FIELDS, keyof ComposeConfig>
true satisfies Same<typeof CONSISTENCY_FIELDS, keyof ConsistencyConfig>
true satisfies Same<typeof CONSISTENCY_MODES, ConsistencyMode>
true satisfies Same<typeof ACTION_OPERATIONS, ActionOperation>
true satisfies Same<typeof ACTION_PHASES, ActionPhase>
true satisfies Same<typeof ACTION_FIELDS, keyof ActionDefinition>
true satisfies Same<typeof SOURCES_FIELDS, keyof SourcesConfig>
true satisfies Same<typeof PATH_SOURCE_FIELDS, keyof PathSource>
true satisfies Same<typeof VOLUME_SOURCE_FIELDS, keyof VolumeSource>
