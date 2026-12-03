// Storage: building a restic repository location for the first-run
// wizard, the credentials it needs, and the write-only secret files
// (internal/web/storage.go).

import { apiRequest } from '../api/client'
import type { SecretWritten, Storage } from '../api/types'
import { GLOBAL_PATH_DEFAULTS, RCLONE_CONFIG_PATH, REPOSITORY_ENV_PATH } from './defaults'

export type RepositoryType = 'local' | 'sftp' | 'rest' | 's3' | 'b2' | 'rclone'

export interface RepositoryForm {
  type: RepositoryType
  /** local: the directory; sftp/s3/b2/rclone: the path in the bucket or remote. */
  path: string
  /** sftp/rest/s3: host (rest/s3: with scheme, e.g. https://s3.example.com). */
  host: string
  /** sftp/rest: user. */
  user: string
  /** rest: password (it becomes part of the URL in config.yaml). */
  password: string
  /** s3/b2: bucket; rclone: remote name. */
  bucket: string
}

export function emptyRepositoryForm(type: RepositoryType = 'local'): RepositoryForm {
  return { type, path: '', host: '', user: '', password: '', bucket: '' }
}

export const REPOSITORY_TYPES: { type: RepositoryType; label: string; hint: string }[] = [
  { type: 'local', label: '本機或掛載的磁碟', hint: '例如外接硬碟或 NFS 掛載點。' },
  { type: 'sftp', label: 'SFTP', hint: '使用 root 的 SSH 金鑰（~/.ssh）連線，不需要額外密碼。' },
  { type: 'rest', label: 'restic REST server', hint: '例如 NAS 上的 rest-server。' },
  { type: 's3', label: 'S3 相容儲存', hint: 'AWS S3、MinIO、Wasabi、Cloudflare R2 等。' },
  { type: 'b2', label: 'Backblaze B2', hint: '' },
  { type: 'rclone', label: 'rclone remote', hint: 'OneDrive、Google Drive 等，需要先建立 rclone remote。' },
]

/** The environment variables each backend reads its credentials from. */
export const ENV_KEYS: Record<RepositoryType, { key: string; label: string; optional?: boolean }[]> = {
  local: [],
  sftp: [],
  rest: [],
  s3: [
    { key: 'AWS_ACCESS_KEY_ID', label: 'Access key ID' },
    { key: 'AWS_SECRET_ACCESS_KEY', label: 'Secret access key' },
    { key: 'AWS_DEFAULT_REGION', label: 'Region', optional: true },
  ],
  b2: [
    { key: 'B2_ACCOUNT_ID', label: 'Account ID / key ID' },
    { key: 'B2_ACCOUNT_KEY', label: 'Application key' },
  ],
  rclone: [],
}

function trimSlashes(path: string): string {
  return path.replace(/^\/+|\/+$/g, '')
}

/** The restic repository string, or an error message. */
export function buildRepository(f: RepositoryForm): { repository: string } | { error: string } {
  const path = f.path.trim()
  const host = f.host.trim().replace(/\/+$/, '')
  switch (f.type) {
    case 'local':
      if (!path.startsWith('/')) return { error: '請輸入絕對路徑，例如 /mnt/backup/restic。' }
      return { repository: path }
    case 'sftp':
      if (!host || !path) return { error: '請輸入主機與路徑。' }
      return { repository: `sftp:${f.user.trim() ? `${f.user.trim()}@` : ''}${host}:${path}` }
    case 'rest': {
      const match = /^(https?):\/\/(.+)$/.exec(host)
      if (!match) return { error: '請輸入 http:// 或 https:// 開頭的位址。' }
      const user = f.user.trim()
      const auth = user ? `${encodeURIComponent(user)}${f.password ? `:${encodeURIComponent(f.password)}` : ''}@` : ''
      const suffix = trimSlashes(path)
      return { repository: `rest:${match[1]}://${auth}${match[2]}/${suffix}` }
    }
    case 's3': {
      if (!/^https?:\/\/./.test(host)) return { error: '請輸入 endpoint，例如 https://s3.amazonaws.com。' }
      if (!f.bucket.trim()) return { error: '請輸入 bucket。' }
      const suffix = trimSlashes(path)
      return { repository: `s3:${host}/${f.bucket.trim()}${suffix ? `/${suffix}` : ''}` }
    }
    case 'b2':
      if (!f.bucket.trim()) return { error: '請輸入 bucket。' }
      return { repository: `b2:${f.bucket.trim()}:${trimSlashes(path)}` }
    case 'rclone':
      if (!/^[\w.+@-][\w.+@ -]*$/.test(f.bucket.trim())) return { error: '請輸入 rclone remote 名稱。' }
      return { repository: `rclone:${f.bucket.trim()}:${trimSlashes(path)}` }
  }
}

export interface InitialConfig {
  hostId: string
  repository: string
  type: RepositoryType
  servicesRoot: string
}

/** The fields config.yaml needs for type beyond the repository. */
export function secretPaths(type: RepositoryType): { repository_env_file?: string; rclone_config?: string } {
  if (ENV_KEYS[type].length) return { repository_env_file: REPOSITORY_ENV_PATH }
  if (type === 'rclone') return { rclone_config: RCLONE_CONFIG_PATH }
  return {}
}

function yamlString(value: string): string {
  return JSON.stringify(value)
}

/** A minimal config.yaml; every other path uses backupctl's default. */
export function initialConfigYaml(c: InitialConfig): string {
  const lines = [
    '# Written by the backupctl web UI setup wizard.',
    'version: 1',
    `host_id: ${yamlString(c.hostId)}`,
    `repository: ${yamlString(c.repository)}`,
  ]
  if (c.servicesRoot && c.servicesRoot !== GLOBAL_PATH_DEFAULTS.services_root) {
    lines.push(`services_root: ${yamlString(c.servicesRoot)}`)
  }
  for (const [key, value] of Object.entries(secretPaths(c.type))) {
    lines.push(`${key}: ${yamlString(value)}`)
  }
  return `${lines.join('\n')}\n`
}

/** host_id: any non-empty string; whitespace would only cause confusion. */
export const HOST_ID = /^\S+$/

export async function loadStorage(): Promise<Storage> {
  return apiRequest<Storage>('/api/storage')
}

/**
 * Writes the restic password file. The administrator password is not sent
 * (admin_password ""): the session's confirmation window authorizes it, or
 * the server answers 403 reauth_required.
 */
export async function writeResticPassword(password: string, version: string) {
  return apiRequest<SecretWritten>('/api/storage/restic-password', {
    method: 'PUT',
    body: { admin_password: '', password },
    ifMatch: version,
  })
}

export async function writeEnv(set: Record<string, string>, remove: string[], version: string) {
  return apiRequest<SecretWritten>('/api/storage/env', { method: 'PUT', body: { set, remove }, ifMatch: version })
}

export async function writeRclone(content: string, remove: string[], version: string) {
  return apiRequest<SecretWritten>('/api/storage/rclone', { method: 'PUT', body: { content, remove }, ifMatch: version })
}

export const ENV_KEY = /^[A-Z][A-Z0-9_]*$/
const RESERVED = [
  'RESTIC_REPOSITORY', 'RESTIC_REPOSITORY_FILE', 'RESTIC_PASSWORD', 'RESTIC_PASSWORD_FILE',
  'RESTIC_PASSWORD_COMMAND', 'RESTIC_CACHE_DIR', 'RCLONE_CONFIG', 'RCLONE_BWLIMIT', 'PATH', 'HOME', 'IFS', 'SHELL',
]

/** Why key cannot go into repository_env_file, or ''. Mirrors restic.ParseEnvFile. */
export function envKeyProblem(key: string): string {
  if (!ENV_KEY.test(key)) return '名稱必須是大寫英文字母、數字與底線，且以字母開頭。'
  if (RESERVED.includes(key) || key.startsWith('LD_')) return `${key} 由 backupctl 管理，不能在這裡設定。`
  return ''
}

/** The [name] sections of pasted rclone.conf text. */
export function rcloneSectionNames(text: string): string[] {
  return [...text.matchAll(/^\s*\[([^\]\n]+)\]\s*$/gm)].map((m) => m[1])
}
