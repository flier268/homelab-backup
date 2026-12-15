// The JSON the backupctl web server returns (internal/web).

export interface SessionInfo {
  csrf: string
  idle_expires_at: string
  absolute_expires_at: string
  idle_timeout_seconds: number
  version: string
  /** The server's clock when it answered. */
  now?: string
  /** While the session's identity confirmation lives: when it ends (server clock). */
  reauth_expires_at?: string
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

/** How to fix a failed check: a command for the host, or an action. */
export interface Remediation {
  suggested_command?: string
  suggested_action?: string
}

export interface ManifestError extends Remediation {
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
  config_fix?: Remediation
  lock: LockHolder | null
  lock_error: string | null
  lock_fix?: Remediation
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
  /**
   * true: the snapshot's service has no backup.yaml under services_root (lost,
   * or a new host during disaster recovery); false: it has one; null: no
   * service tag, or services_root could not be read.
   */
  manifest_missing?: boolean | null
}

export interface SnapshotList {
  snapshots: Snapshot[]
  /** Why services_root could not be read (manifest_missing is then null). */
  manifest_error?: string | null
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

/** The kinds that need the admin password and a typed confirmation word. */
export type DestructiveKind = 'restore-apply' | 'snapshot-delete' | 'restore-clean' | 'restore-install-manifest'

export type TaskStatus = 'starting' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'lost'

export interface TaskRequest {
  kind: TaskKind
  services?: string[]
  snapshot?: string
  dry_run?: boolean
}

/** POST /api/tasks for a destructive kind. */
export type DestructiveRequest =
  | { kind: 'restore-apply'; services: [string]; restore_id: string; start: boolean; confirm: string; admin_password: string }
  | { kind: 'snapshot-delete'; services: [string]; snapshot: string; prune: boolean; confirm: string; admin_password: string }
  | { kind: 'restore-clean'; targets: string[]; confirm: string; admin_password: string }
  | {
      kind: 'restore-install-manifest'
      services: [string]
      restore_id: string
      sha256: string
      confirm: string
      admin_password: string
    }

/** GET /api/restores/{service}/{id}/manifest: a restore's _meta/backup.yaml. */
export interface ManifestReview {
  service: string
  content: string
  sha256: string
  /** Where it is (or would be) installed under services_root. */
  target: string
  /** The service already has a local backup.yaml. */
  installed: boolean
  /** target is taken by another file. */
  target_exists: boolean
  /** Why it cannot be installed ("" when it can). */
  problem: string
}

export interface TaskInfo {
  id: string
  kind: TaskKind | DestructiveKind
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
  kinds: (TaskKind | DestructiveKind)[]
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

/** An editable config file (GET/PUT /api/config, /api/manifest). */
export interface FileDoc {
  path: string
  exists: boolean
  content: string
  etag: string
  /** config.yaml only: still the example "install" wrote. */
  is_example?: boolean
  /** A backup.yaml that does not exist yet: what to prefill. */
  compose?: ComposeSummary
}

/** How to repair an unsafe owner or mode of control files. */
export interface PermissionFix {
  fix_commands?: string[]
  /** A directory above services_root needs a look; no command for it. */
  manual_review?: boolean
}

/** GET /api/compose: names and paths the Compose files declare. */
export interface ComposeSummary extends PermissionFix {
  files: string[]
  env_file: string
  services: string[]
  /** name is set for external volumes only. */
  volumes: Array<{ key: string; name?: string }>
  paths: Array<{ path: string; file: boolean; services: string[] }>
  /** database: the service whose raw data this is. */
  skipped: Array<{ value: string; reason: string; database?: string }>
  /**
   * kind is empty for a database without backup scripts. volumes and paths
   * are the raw data files, which the lists above leave out.
   */
  databases: Array<{
    service: string
    kind: string
    /** data: the raw data's directory in a volume that also holds other files. */
    volumes: Array<{ key: string; name?: string; data?: string }>
    paths: ComposeSummary['paths']
  }>
  error: string
}

export interface ManifestFile extends Remediation {
  dir: string
  path: string
  exists: boolean
  service: string | null
  error: string | null
}

export interface ManifestList {
  services_root: string
  manifests: ManifestFile[]
}

/** PUT /api/manifest/schedule: empty strings leave a field out. */
export interface ScheduleEdit {
  cron: string
  enabled: boolean
  retry_after: string
  max_lateness: string
}

export interface CronPreview {
  cron: string
  timezone: string
  /** The runs on the server's wall clock (the cron's time zone). */
  next_local?: string[]
  next: string[]
}

export interface SecretFile extends Remediation {
  field: string
  path: string | null
  exists: boolean
  version: string
  modified_at: string | null
  error: string | null
}

export interface RcloneRemote {
  name: string
  type: string
}

export interface Storage {
  repository: string | null
  config_error: string | null
  config_fix?: Remediation
  password_file: SecretFile
  repository_env_file: SecretFile
  env_keys: string[]
  rclone_config: SecretFile
  rclone_remotes: RcloneRemote[]
  rclone_version: string | null
  rclone_required: boolean
}

export interface SecretWritten {
  path: string
  version: string
  modified_at: string | null
}

/** GET /api/rclone/providers: one backend rclone can configure. */
export interface RcloneProvider {
  name: string
  description: string
}

export interface RcloneWizardExample {
  value: string
  help: string
}

/** A question of rclone's config state machine. */
export interface RcloneWizardQuestion {
  name: string
  help: string
  /** Never set for a password. */
  default: string
  examples: RcloneWizardExample[]
  /** The answer must be one of examples. */
  exclusive: boolean
  required: boolean
  password: boolean
  sensitive: boolean
  advanced: boolean
  type: string
}

/** /api/rclone/wizard: where the rclone remote wizard is. */
export interface RcloneWizardStep {
  name: string
  backend: string
  state: string
  question: RcloneWizardQuestion | null
  /** rclone's complaint about the previous answer. */
  error: string
  /** Set while rclone waits for an OAuth login. */
  login_url: string | null
  /** Where that login returns to (its redirect_uri). */
  callback_url: string | null
  done: boolean
  /** Keys of the finished remote (values are never sent). */
  keys: string[]
}

/** GET /api/restores: one restore_root/SERVICE/RESTORE_ID directory. */
export interface DownloadedRestore {
  service: string
  id: string
  path: string
  created_at: string | null
}

export interface RestoreList {
  restore_root: string
  restores: DownloadedRestore[]
}

/** GET /api/units/{unit}/log. */
export interface UnitLog {
  unit: string
  log: string
}

/** POST /api/login when the authenticator app is on: the second step. */
export interface SecondFactorAnswer {
  second_factor: 'totp'
  ticket: string
}

/** GET /api/login/methods (before signing in). */
export interface LoginMethods {
  /** A passkey can sign in on this host name. */
  passkey: boolean
  /** An administrator password is set (false: passkeys only). */
  password: boolean
}

/** Why passkeys cannot work at this address ("" when they can). */
export type PasskeyProblem = '' | 'ip-address' | 'insecure'

export interface PasskeyInfo {
  id: string
  name: string
  rp_id: string
  created: string
  last_used: string | null
}

/** GET /api/mfa. */
export interface MFAStatus {
  /** An administrator password is set (false: passkeys only). */
  password: boolean
  totp: boolean
  totp_enabled_at: string | null
  passkeys: PasskeyInfo[]
  /** The host name passkeys created here belong to ("" on an IP address). */
  rp_id: string
  passkey_problem: PasskeyProblem
}

/** POST /api/mfa/totp/setup. */
export interface TOTPSetup {
  secret: string
  /** otpauth://totp/… for the QR code. */
  uri: string
}

/** POST /api/login/passkey/options: for navigator.credentials.get. */
export interface PasskeyRequestOptionsJSON {
  challenge: string
  rpId: string
  timeout: number
  userVerification: UserVerificationRequirement
  /** POST /api/reauth/passkey/options: the passkeys of this host name. */
  allowCredentials?: { type: 'public-key'; id: string }[]
}

/** POST /api/mfa/passkeys/options: for navigator.credentials.create (binary fields base64url). */
export interface PasskeyCreationOptionsJSON {
  challenge: string
  rp: { id: string; name: string }
  user: { id: string; name: string; displayName: string }
  pubKeyCredParams: { type: 'public-key'; alg: number }[]
  timeout: number
  attestation: AttestationConveyancePreference
  excludeCredentials: { type: 'public-key'; id: string }[]
  authenticatorSelection: { residentKey: ResidentKeyRequirement; userVerification: UserVerificationRequirement }
}

/** POST /api/login/passkey (all base64url). */
export interface PasskeyLoginBody {
  challenge: string
  id: string
  client_data_json: string
  authenticator_data: string
  signature: string
}

/** POST /api/mfa/passkeys without the name (all base64url). */
export interface PasskeyRegistrationBody {
  challenge: string
  id: string
  client_data_json: string
  authenticator_data: string
  public_key: string
  public_key_algorithm: number
}

/** POST /api/mfa/passkeys. */
export interface PasskeyAdded {
  id: string
  name: string
  rp_id: string
}

/** GET /api/notifications (internal/web/notifications.go). */
export interface WebhookStatus {
  name: string
  type: string
  min_level: string
  events: string[]
  enabled: boolean
  method?: string
  content_type?: string
  body?: string
  /** If-Match of a write to this webhook (its settings and URL file). */
  version: string
  url_file: SecretFile
}

/** POST and PUT /api/notifications/webhooks. */
export interface WebhookSaved {
  name: string
  version: string
}

/** DELETE /api/notifications/webhooks/{name}. */
export interface WebhookDeleted {
  name: string
  /** Why the URL file was kept although its deletion was asked for. */
  url_file_error: string | null
}

export interface Notifications {
  config_error: string | null
  config_fix?: Remediation
  /** null while config.yaml cannot be loaded. */
  healthchecks: HealthchecksStatus | null
  webhooks: WebhookStatus[]
}

export interface HealthchecksStatus {
  /** If-Match of a write, also while nothing is configured. */
  version: string
  url_file: SecretFile
}

export interface WebhookTestResult extends Remediation {
  ok: boolean
  error: string | null
}
