// The first-run wizard's steps and where the installation stands.

import type { Storage } from '../api/types'
import { ENV_KEYS } from './storage'

export type SetupStep = 'config' | 'secrets' | 'repository' | 'service' | 'backup' | 'timer' | 'done'

export const SETUP_STEPS: { step: SetupStep; title: string }[] = [
  { step: 'config', title: '主機與儲存位置' },
  { step: 'secrets', title: '密碼與憑證' },
  { step: 'repository', title: '連線與初始化' },
  { step: 'service', title: '第一個服務' },
  { step: 'backup', title: '第一次備份' },
  { step: 'timer', title: '啟用排程' },
]

export interface SetupFacts {
  configExists: boolean
  configError: string | null
  passwordExists: boolean
  /** Credentials the repository type needs are in place (or none are needed). */
  credentialsReady: boolean
  /** The last repo test succeeded in this wizard (null: not run yet). */
  repositoryReady: boolean | null
  services: number
  anySuccess: boolean
  timerEnabled: boolean
}

/** The first step that is not done yet. */
export function currentStep(f: SetupFacts): SetupStep {
  if (!f.configExists || f.configError) return 'config'
  if (!f.passwordExists || !f.credentialsReady) return 'secrets'
  if (!f.anySuccess && f.repositoryReady !== true) return 'repository'
  if (f.services === 0) return 'service'
  if (!f.anySuccess) return 'backup'
  if (!f.timerEnabled) return 'timer'
  return 'done'
}

export function stepIndex(step: SetupStep): number {
  const i = SETUP_STEPS.findIndex((s) => s.step === step)
  return i === -1 ? SETUP_STEPS.length : i
}

/** The type of a repository string (for which credentials it needs). */
export function repositoryKind(repository: string): 'local' | 'sftp' | 'rest' | 's3' | 'b2' | 'rclone' | 'other' {
  if (repository.startsWith('/')) return 'local'
  const scheme = /^([a-z0-9]+):/.exec(repository)?.[1]
  switch (scheme) {
    case 'sftp':
    case 'rest':
    case 's3':
    case 'b2':
    case 'rclone':
      return scheme
    default:
      return 'other'
  }
}

/** Whether the credentials the repository's backend needs are in place. */
export function credentialsReady(storage: Storage): boolean {
  const repository = storage.repository ?? ''
  const kind = repositoryKind(repository)
  if (kind === 's3' || kind === 'b2') {
    return ENV_KEYS[kind].every((f) => f.optional || storage.env_keys.includes(f.key))
  }
  if (kind === 'rclone') {
    const remote = /^rclone:([^:]+):/.exec(repository)?.[1]
    return storage.rclone_version !== null && storage.rclone_remotes.some((r) => r.name === remote)
  }
  return true
}
