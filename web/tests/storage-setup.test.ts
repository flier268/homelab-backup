import { describe, expect, it, vi } from 'vitest'
import type { Storage, TaskInfo } from '../src/api/types'
import { debounce, scheduleOf, scheduleProblems } from '../src/domain/schedules'
import { credentialsReady, currentStep, repositoryKind, type SetupFacts } from '../src/domain/setup'
import {
  buildRepository,
  emptyRepositoryForm,
  envKeyProblem,
  initialConfigYaml,
  rcloneSectionNames,
  type RepositoryForm,
} from '../src/domain/storage'
import { runTask } from '../src/domain/tasks'
import { parseEditorDocument } from '../src/domain/yaml'
import { validateDocument } from '../src/domain/validation'

function form(overrides: Partial<RepositoryForm>): RepositoryForm {
  return { ...emptyRepositoryForm(overrides.type), ...overrides }
}

describe('repository builder', () => {
  it('builds every backend', () => {
    expect(buildRepository(form({ type: 'local', path: '/mnt/backup/restic' }))).toEqual({ repository: '/mnt/backup/restic' })
    expect(buildRepository(form({ type: 'local', path: 'relative' }))).toHaveProperty('error')
    expect(buildRepository(form({ type: 'sftp', user: 'backup', host: 'nas.lan', path: '/srv/restic' })))
      .toEqual({ repository: 'sftp:backup@nas.lan:/srv/restic' })
    expect(buildRepository(form({ type: 'rest', host: 'https://nas.lan:8000/', user: 'u', password: 'p@ss', path: '/server-a' })))
      .toEqual({ repository: 'rest:https://u:p%40ss@nas.lan:8000/server-a' })
    expect(buildRepository(form({ type: 'rest', host: 'nas.lan' }))).toHaveProperty('error')
    expect(buildRepository(form({ type: 's3', host: 'https://s3.example.com', bucket: 'b', path: 'host-a/' })))
      .toEqual({ repository: 's3:https://s3.example.com/b/host-a' })
    expect(buildRepository(form({ type: 'b2', bucket: 'b', path: '/restic' }))).toEqual({ repository: 'b2:b:restic' })
    expect(buildRepository(form({ type: 'rclone', bucket: 'onedrive', path: 'Backups/restic' })))
      .toEqual({ repository: 'rclone:onedrive:Backups/restic' })
    expect(buildRepository(form({ type: 'rclone', bucket: '' }))).toHaveProperty('error')
  })

  it('writes a minimal config.yaml the editor accepts', () => {
    const yaml = initialConfigYaml({ hostId: 'server-a', repository: 's3:https://s3.example.com/b', type: 's3', servicesRoot: '/srv/stacks' })
    expect(yaml).toContain('repository_env_file: "/etc/homelab-backup/repository.env"')
    expect(yaml).not.toContain('services_root')
    const doc = parseEditorDocument(yaml)
    expect(doc.kind).toBe('global')
    expect(validateDocument(doc)).toEqual([])
    const rclone = initialConfigYaml({ hostId: 'h', repository: 'rclone:od:x', type: 'rclone', servicesRoot: '/opt/stacks' })
    expect(rclone).toContain('rclone_config: "/etc/homelab-backup/rclone/rclone.conf"')
    expect(rclone).toContain('services_root: "/opt/stacks"')
    expect(validateDocument(parseEditorDocument(rclone))).toEqual([])
  })

  it('checks env keys like the server', () => {
    expect(envKeyProblem('AWS_ACCESS_KEY_ID')).toBe('')
    expect(envKeyProblem('aws')).not.toBe('')
    expect(envKeyProblem('RESTIC_PASSWORD')).toContain('backupctl')
    expect(envKeyProblem('LD_PRELOAD')).not.toBe('')
  })

  it('finds pasted rclone sections', () => {
    expect(rcloneSectionNames('[onedrive]\ntype = onedrive\n\n[ nas ]\n[b2 x]\n')).toEqual(['onedrive', ' nas ', 'b2 x'])
  })
})

function storage(overrides: Partial<Storage>): Storage {
  const file = { field: '', path: '/etc/x', exists: true, version: 'v', modified_at: null, error: null }
  return {
    repository: '/mnt/r', config_error: null, password_file: file, repository_env_file: file, env_keys: [],
    rclone_config: file, rclone_remotes: [], rclone_version: 'v1.68.2', rclone_required: false, ...overrides,
  }
}

describe('setup progress', () => {
  const done: SetupFacts = {
    configExists: true, configError: null, passwordExists: true, credentialsReady: true,
    repositoryReady: null, services: 1, anySuccess: true, timerEnabled: true,
  }

  it('starts at the first unfinished step', () => {
    expect(currentStep({ ...done, configExists: false })).toBe('config')
    expect(currentStep({ ...done, configError: 'bad' })).toBe('config')
    expect(currentStep({ ...done, passwordExists: false })).toBe('secrets')
    expect(currentStep({ ...done, credentialsReady: false })).toBe('secrets')
    expect(currentStep({ ...done, anySuccess: false })).toBe('repository')
    expect(currentStep({ ...done, anySuccess: false, repositoryReady: true, services: 0 })).toBe('service')
    expect(currentStep({ ...done, anySuccess: false, repositoryReady: true })).toBe('backup')
    expect(currentStep({ ...done, timerEnabled: false })).toBe('timer')
    expect(currentStep(done)).toBe('done')
  })

  it('knows which credentials a backend needs', () => {
    expect(repositoryKind('/mnt/r')).toBe('local')
    expect(repositoryKind('rest:https://u:***@h/')).toBe('rest')
    expect(repositoryKind('azure:x:/')).toBe('other')
    expect(credentialsReady(storage({ repository: 's3:https://h/b', env_keys: ['AWS_ACCESS_KEY_ID'] }))).toBe(false)
    expect(credentialsReady(storage({ repository: 's3:https://h/b', env_keys: ['AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY'] }))).toBe(true)
    expect(credentialsReady(storage({ repository: 'rclone:od:x', rclone_remotes: [{ name: 'other', type: 'drive' }] }))).toBe(false)
    expect(credentialsReady(storage({ repository: 'rclone:od:x', rclone_remotes: [{ name: 'od', type: 'onedrive' }] }))).toBe(true)
    expect(credentialsReady(storage({ repository: 'rclone:od:x', rclone_version: null, rclone_remotes: [{ name: 'od', type: 'onedrive' }] }))).toBe(false)
    expect(credentialsReady(storage({ repository: '/mnt/r' }))).toBe(true)
  })
})

describe('schedules', () => {
  it('reads the schedule block', () => {
    expect(scheduleOf('schedule:\n  cron: "0 3 * * *"\n  enabled: false\n  retry_after: 1h\n'))
      .toEqual({ cron: '0 3 * * *', enabled: false, retry_after: '1h', max_lateness: '' })
    expect(scheduleOf('service: x\n')).toEqual({ cron: '', enabled: true, retry_after: '', max_lateness: '' })
    expect(scheduleOf(': : bad')).toEqual({ cron: '', enabled: true, retry_after: '', max_lateness: '' })
  })

  it('flags problems before the server does', () => {
    expect(scheduleProblems({ cron: '', enabled: true, retry_after: '', max_lateness: '' })).toHaveLength(1)
    expect(scheduleProblems({ cron: '', enabled: false, retry_after: '', max_lateness: '' })).toEqual([])
    expect(scheduleProblems({ cron: '* *', enabled: true, retry_after: '30x', max_lateness: '2h' })).toHaveLength(2)
  })

  it('debounces', () => {
    vi.useFakeTimers()
    const fn = vi.fn()
    const d = debounce(fn, 100)
    d(1)
    d(2)
    vi.advanceTimersByTime(99)
    expect(fn).not.toHaveBeenCalled()
    vi.advanceTimersByTime(1)
    expect(fn).toHaveBeenCalledWith(2)
    d(3)
    d.cancel()
    vi.advanceTimersByTime(200)
    expect(fn).toHaveBeenCalledTimes(1)
    vi.useRealTimers()
  })
})

describe('runTask', () => {
  it('starts a task and polls until it ends', async () => {
    const states: TaskInfo['status'][] = ['running', 'failed']
    const base = { id: 't1', kind: 'repo-test', created_at: '', argv: [], started_at: null, finished_at: null, cancel_requested: false } as const
    const request = vi.fn(async (path: string) => {
      if (path === '/api/tasks') return { ...base, status: 'starting', exit_code: null }
      const status = states.shift()!
      return { ...base, status, exit_code: status === 'failed' ? 10 : null }
    })
    const seen: string[] = []
    const info = await runTask({ kind: 'repo-test' }, (i) => seen.push(i.status), 1, {
      request: request as never,
      sleep: async () => {},
    })
    expect(info.exit_code).toBe(10)
    expect(seen).toEqual(['starting', 'running', 'failed'])
    expect(request.mock.calls[1]).toEqual(['/api/tasks/t1', { poll: true }])
  })
})

describe('needsSetup', () => {
  const doc = (over: Record<string, unknown>) =>
    (async () => ({ path: '/etc/homelab-backup/config.yaml', exists: true, content: '', etag: 'e', ...over })) as never
  it('opens the wizard for a missing config or the installed example only', async () => {
    const { needsSetup } = await import('../src/composables/useFirstRun')
    expect(await needsSetup(doc({ exists: false, etag: 'absent' }))).toBe(true)
    expect(await needsSetup(doc({ is_example: true }))).toBe(true)
    expect(await needsSetup(doc({ is_example: false }))).toBe(false)
    expect(await needsSetup((async () => { throw new Error('x') }) as never)).toBe(false)
  })
})
