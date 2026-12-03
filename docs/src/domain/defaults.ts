import type { GlobalConfig, ServiceManifest } from './types'

// The values backupctl uses for path fields a config.yaml omits
// (internal/config Defaults).
export const GLOBAL_PATH_DEFAULTS = {
  services_root: '/srv/stacks',
  password_file: '/etc/homelab-backup/restic-password',
  staging_root: '/var/lib/homelab-backup/staging',
  restore_root: '/var/lib/homelab-backup/restores',
  state_root: '/var/lib/homelab-backup/state',
  cache_root: '/var/cache/homelab-backup/restic',
  lock_file: '/run/homelab-backup/backupctl.lock',
  volume_helper_image: 'homelab/volume-rsync:1',
} as const

export const RCLONE_CONFIG_PATH = '/etc/homelab-backup/rclone/rclone.conf'
export const REPOSITORY_ENV_PATH = '/etc/homelab-backup/repository.env'

export function createGlobalConfig(): GlobalConfig {
  return {
    version: 1,
    host_id: 'server-a',
    repository: '/mnt/backup/restic/server-a',
    check: { read_data_subset: '5%' },
  }
}

export function createServiceManifest(): ServiceManifest {
  return {
    version: 1,
    service: 'my-service',
    enabled: true,
    schedule: {
      cron: '0 */6 * * *',
      retry_after: '30m',
      max_lateness: '2h',
    },
    retention: {
      keep_last: 8,
      keep_daily: 14,
      keep_weekly: 8,
      keep_monthly: 12,
    },
    compose: {
      files: ['compose.yaml'],
      env_file: '.env',
    },
    consistency: {
      mode: 'stop',
      timeout: 120,
    },
    actions: {
      backup: {
        before: [],
        after: [],
        finally: [],
        on_success: [],
        on_failure: [],
      },
      restore: {
        before: [],
        after: [],
        finally: [],
        on_success: [],
        on_failure: [],
      },
    },
    sources: {
      paths: [{ id: 'compose', path: 'compose.yaml' }],
      volumes: [],
    },
  }
}
