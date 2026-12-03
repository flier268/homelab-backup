// The JSON the backupctl web server returns (internal/web).

export interface SessionInfo {
  csrf: string
  idle_expires_at: string
  absolute_expires_at: string
  idle_timeout_seconds: number
  version: string
}

export interface LockHolder {
  pid: number
  started: string
}

export type LastResult = 'success' | 'failed' | 'running' | null

export interface ServiceStatus {
  service: string
  name: string
  path: string
  enabled: boolean
  cron: string | null
  schedule_enabled: boolean
  due: boolean
  schedule_status: string
  next_run_at: string | null
  last_result: LastResult
  last_success_at: string | null
  last_attempt_at: string | null
  last_duration_seconds: number | null
  last_error: string | null
  last_retention_error: string | null
  stale: boolean
  last_success_age_seconds: number | null
  max_success_age_seconds: number | null
  error: string | null
}

export interface ManifestError {
  path: string
  error: string
}

export interface UnitStatus {
  unit: string
  active_state: string
  sub_state: string
  unit_file_state: string
  result: string
  next_run: string
  last_run: string
}

export interface Dashboard {
  now: string
  version: string
  host_id: string | null
  repository: string | null
  config_error: string | null
  lock: LockHolder | null
  lock_error: string | null
  services: ServiceStatus[]
  manifest_errors: ManifestError[]
  units: UnitStatus[]
  units_error: string | null
}

export interface Snapshot {
  id: string
  short_id: string
  time: string
  hostname: string
  paths: string[]
  tags: string[]
  service: string | null
}

export interface SnapshotList {
  snapshots: Snapshot[]
}

export type TaskKind =
  | 'backup'
  | 'validate'
  | 'repo-test'
  | 'repo-check'
  | 'repo-maintain'
  | 'repo-unlock'
  | 'repo-init'
  | 'restore'

export type TaskStatus = 'starting' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'lost'

export interface TaskRequest {
  kind: TaskKind
  services?: string[]
  snapshot?: string
  dry_run?: boolean
}

export interface TaskInfo {
  id: string
  kind: TaskKind
  services?: string[]
  snapshot?: string
  dry_run?: boolean
  created_at: string
  client?: string
  argv: string[]
  status: TaskStatus
  started_at: string | null
  finished_at: string | null
  exit_code: number | null
  cancel_requested: boolean
}

export interface TaskOverview {
  backend: string
  survives_restart: boolean
  unavailable: string | null
  kinds: TaskKind[]
  tasks: TaskInfo[]
}

export interface TaskLogChunk {
  data: string
  offset: number
  size: number
  status: TaskStatus
  done: boolean
}

export interface AuditEntry {
  time: string
  client: string
  action: string
  detail?: string
}

export interface AuditList {
  entries: AuditEntry[]
}
