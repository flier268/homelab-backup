import { CronExpressionParser } from 'cron-parser'
import type {
  ActionDefinition,
  EditorDocument,
  GlobalConfig,
  PathSource,
  ServiceManifest,
  ValidationIssue,
} from './types'
import { GLOBAL_PATH_DEFAULTS } from './defaults'
import { RETENTION_FIELDS } from './schemaKeys'
import {
  CUSTOM_METHODS,
  NOTIFICATION_EVENTS,
  NOTIFICATION_LEVELS,
  WEBHOOK_NAME_PATTERN,
  WEBHOOK_TYPES,
} from './notifications'

export const SAFE_ID = /^[A-Za-z0-9][A-Za-z0-9_.-]*$/
const DISPLAY_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]*(?: [A-Za-z0-9][A-Za-z0-9_.-]*)*$/
const DURATION = /^[1-9]\d*[mhdw]$/
const VOLUME_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]*$/
const USER_NAME = /^[a-z_][a-z0-9_-]{0,31}$/
const NUMERIC_IDENTITY = /^(\d+):(\d+)$/

function issue(path: string, message: string): ValidationIssue {
  return { path, message }
}

function requiredString(
  issues: ValidationIssue[],
  value: unknown,
  path: string,
): value is string {
  if (typeof value !== 'string' || value.length === 0) {
    issues.push(issue(path, '必須是非空字串'))
    return false
  }
  return true
}

export function normalizePath(path: string): string {
  const absolute = path.startsWith('/')
  const parts = path.split('/').filter((part) => part && part !== '.')
  const stack: string[] = []
  for (const part of parts) {
    if (part !== '..') stack.push(part)
    else if (stack.length && stack.at(-1) !== '..') stack.pop()
    else if (!absolute) stack.push(part)
  }
  const root = path.startsWith('//') && !path.startsWith('///') ? '//' : absolute ? '/' : ''
  return root + stack.join('/') || '.'
}

export function pathsOverlap(left: string, right: string): boolean {
  const a = normalizePath(left).replace(/\/+$/, '')
  const b = normalizePath(right).replace(/\/+$/, '')
  return a === b || a.startsWith(`${b}/`) || b.startsWith(`${a}/`)
}

export function servicePath(path: string, directory: string): string {
  return normalizePath(path.startsWith('/') ? path : `${directory}/${path}`)
}

function collectNamedPaths(
  entries: readonly (readonly [string, unknown])[],
): Array<[string, string]> {
  const paths: Array<[string, string]> = []
  entries.forEach(([name, value]) => {
    if (typeof value === 'string' && value.length) paths.push([name, value])
  })
  return paths
}

function isValidCron(value: string): boolean {
  const fields = value.trim().split(/\s+/)
  if (fields.length !== 5) return false
  fields[4] = fields[4].replace(/-sun(?=($|[,/]))/gi, '-7')
  try {
    CronExpressionParser.parse(fields.join(' ')).next()
    return true
  } catch {
    return false
  }
}

// localRepositoryPath mirrors backupctl: "/path" and "local:/path" are local
// repositories; every other backend returns "".
function localRepositoryPath(repository: string): string {
  if (repository.startsWith('/')) return repository
  if (repository.startsWith('local:/')) return repository.slice('local:'.length)
  return ''
}

function validateAlert(issues: ValidationIssue[], alert: GlobalConfig['alert']): void {
  if (!alert) return
  for (const key of ['max_success_age', 'max_lock_age'] as const) {
    const value = alert[key]
    if (value === undefined || value === '') continue
    if (typeof value !== 'string' || !DURATION.test(value.trim().toLowerCase())) {
      issues.push(issue(`alert.${key}`, '必須是 <數字><m|h|d|w>，例如 36h、13h 或 2d'))
    }
  }
  if (alert.notify_url_file && !alert.notify_url_file.startsWith('/')) {
    issues.push(issue('alert.notify_url_file', '必須是絕對路徑'))
  }
  const seen = new Set<string>()
  const events = new Set(NOTIFICATION_EVENTS.map((e) => e.name))
  const types = new Set<string>(WEBHOOK_TYPES.map((t) => t.value))
  const levels = new Set<string>(NOTIFICATION_LEVELS.map((l) => l.value))
  ;(alert.webhooks ?? []).forEach((hook, index) => {
    const path = `alert.webhooks[${index}]`
    if (typeof hook.name !== 'string' || !WEBHOOK_NAME_PATTERN.test(hook.name)) {
      issues.push(issue(`${path}.name`, '名稱須為 1–64 個英數字、.、_ 或 -'))
    } else if (/^(y|n|yes|no|on|off|true|false)$/i.test(hook.name)) {
      issues.push(issue(`${path}.name`, 'backupctl 會把 yes、no、on、off 等讀成布林值，請換一個名稱'))
    } else if (seen.has(hook.name)) {
      issues.push(issue(`${path}.name`, `名稱 ${hook.name} 重複`))
    } else {
      seen.add(hook.name)
    }
    if (!types.has(hook.type)) issues.push(issue(`${path}.type`, '請選擇支援的 webhook 類型'))
    if (typeof hook.url_file !== 'string' || !hook.url_file.startsWith('/')) {
      issues.push(issue(`${path}.url_file`, 'URL 檔必須是絕對路徑'))
    }
    if (hook.min_level !== undefined && !levels.has(hook.min_level)) {
      issues.push(issue(`${path}.min_level`, '等級必須是 info、warning 或 error'))
    }
    const unknown = (hook.events ?? []).filter((e) => !events.has(e))
    if (unknown.length) issues.push(issue(`${path}.events`, `不支援的事件：${unknown.join(', ')}`))
    if (hook.type === 'custom') {
      if (hook.method && !CUSTOM_METHODS.includes(hook.method)) {
        issues.push(issue(`${path}.method`, `HTTP 方法必須是 ${CUSTOM_METHODS.join('、')}`))
      }
      if (hook.method === 'GET' && hook.body) {
        issues.push(issue(`${path}.body`, 'GET 不能帶內容；請把值放進網址範本'))
      }
      if (hook.content_type && /[\r\n]/.test(hook.content_type)) {
        issues.push(issue(`${path}.content_type`, 'Content-Type 必須是一行'))
      }
      const unbalanced = (hook.body ?? '').split('{{').length !== (hook.body ?? '').split('}}').length
      if (unbalanced) issues.push(issue(`${path}.body`, '範本的 {{ 與 }} 數量不一致'))
    }
  })
}

function validateGlobal(config: GlobalConfig): ValidationIssue[] {
  const issues: ValidationIssue[] = []
  if (config.version !== 1) issues.push(issue('version', '目前只支援 version: 1'))
  requiredString(issues, config.host_id, 'host_id')
  requiredString(issues, config.repository, 'repository')
  const engine = config.docker_command
  if (engine !== undefined && engine !== '' && (typeof engine !== 'string' ||
    /[\s\0]/u.test(engine) || engine === '.' || engine === '..' ||
    (engine.includes('/') && !engine.startsWith('/')))) {
    issues.push(issue('docker_command', '請填入不含空白的指令名稱或絕對路徑'))
  }
  for (const key of Object.keys(GLOBAL_PATH_DEFAULTS) as (keyof typeof GLOBAL_PATH_DEFAULTS)[]) {
    if (config[key] !== undefined && typeof config[key] !== 'string') {
      issues.push(issue(key, '必須是字串；留空表示使用預設值'))
    }
  }
  for (const key of ['rclone_config', 'repository_env_file'] as const) {
    const value = config[key]
    if (value === undefined || value === '') continue
    if (typeof value !== 'string' || !value.startsWith('/')) {
      issues.push(issue(key, '必須是絕對路徑'))
    }
  }
  validateAlert(issues, config.alert)
  const repository = typeof config.repository === 'string' ? config.repository : ''
  if (repository.startsWith('rclone:') && !config.rclone_config) {
    issues.push(issue('rclone_config', 'rclone: repository 必須設定 rclone 設定檔'))
  }
  // Effective values: what backupctl uses after filling in the defaults.
  const effective = (key: keyof typeof GLOBAL_PATH_DEFAULTS): string => (
    typeof config[key] === 'string' && config[key] ? config[key] as string : GLOBAL_PATH_DEFAULTS[key]
  )
  const separated = collectNamedPaths([
    ['services_root', effective('services_root')],
    ['staging_root', effective('staging_root')],
    ['restore_root', effective('restore_root')],
  ])
  for (let left = 0; left < separated.length; left += 1) {
    for (let right = left + 1; right < separated.length; right += 1) {
      if (pathsOverlap(separated[left][1], separated[right][1])) {
        issues.push(issue(
          separated[right][0],
          `${separated[left][0]} 與 ${separated[right][0]} 不可重疊`,
        ))
      }
    }
  }
  const protectedPaths = collectNamedPaths([
    ['password_file', effective('password_file')],
    ['rclone_config', config.rclone_config],
    ['repository_env_file', config.repository_env_file],
    ['cache_root', effective('cache_root')],
    ['state_root', effective('state_root')],
    ['lock_file', effective('lock_file')],
    ['repository', localRepositoryPath(repository)],
  ])
  const workspaceRoots = collectNamedPaths([
    ['staging_root', effective('staging_root')],
    ['restore_root', effective('restore_root')],
  ])
  workspaceRoots.forEach(([rootName, root]) => {
    protectedPaths.forEach(([pathName, path]) => {
      if (pathsOverlap(root, path)) {
        issues.push(issue(pathName, `${rootName} 與 ${pathName} 不可重疊`))
      }
    })
  })
  if (config.rclone?.bwlimit !== undefined
      && typeof config.rclone.bwlimit !== 'string') {
    issues.push(issue('rclone.bwlimit', '必須是字串'))
  }
  if (config.check?.read_data_subset !== undefined
      && (typeof config.check.read_data_subset !== 'string'
        || config.check.read_data_subset === '')) {
    issues.push(issue('check.read_data_subset', '若設定此欄位，必須是非空字串'))
  }
  return issues
}

function validateAction(
  action: ActionDefinition,
  path: string,
  issues: ValidationIssue[],
): void {
  requiredString(issues, action.name, `${path}.name`)
  if (requiredString(issues, action.run_as, `${path}.run_as`)) {
    const numeric = NUMERIC_IDENTITY.exec(action.run_as)
    const numericIsSafe = numeric !== null
      && Number(numeric[1]) <= 2 ** 32 - 2
      && Number(numeric[2]) <= 2 ** 32 - 2
    if (!USER_NAME.test(action.run_as) && !numericIsSafe) {
      issues.push(issue(
        `${path}.run_as`,
        '必須是本機帳號名稱或 UID:GID，數值不可超過 2^32-2',
      ))
    }
  }
  const hasCommand = action.command !== undefined
  const hasScript = action.script !== undefined
  if (hasCommand === hasScript) {
    issues.push(issue(path, 'command 與 script 必須擇一設定'))
  } else if (hasCommand) {
    if (!Array.isArray(action.command) || !action.command.length
        || action.command.some((part) => typeof part !== 'string' || !part)) {
      issues.push(issue(`${path}.command`, '至少需要一個非空 argv 參數'))
    } else if (action.command[0].includes('/') && !action.command[0].startsWith('/')) {
      issues.push(issue(
        `${path}.command[0]`,
        '含有 / 的 executable 必須使用絕對路徑',
      ))
    }
  } else if (typeof action.script !== 'string' || !action.script) {
    issues.push(issue(`${path}.script`, '必須是非空 Bash script'))
  }
  if (action.timeout !== undefined
      && (!Number.isInteger(action.timeout) || action.timeout <= 0)) {
    issues.push(issue(`${path}.timeout`, '必須是大於 0 的整數'))
  }
  if (action.required !== undefined && typeof action.required !== 'boolean') {
    issues.push(issue(`${path}.required`, '必須是布林值'))
  }
  if (action.skip_if_not_running !== undefined) {
    const containers = [action.skip_if_not_running].flat()
    if (path.startsWith('actions.restore')) {
      issues.push(issue(`${path}.skip_if_not_running`, '只支援 actions.backup'))
    } else if (!containers.length
        || containers.some((name) => typeof name !== 'string' || !VOLUME_NAME.test(name))) {
      issues.push(issue(`${path}.skip_if_not_running`, '必須是容器名稱或非空的容器名稱清單'))
    }
  }
}

export function composeControlFiles(manifest: ServiceManifest): Array<{ path: string; file: string }> {
  if (manifest.consistency?.mode === 'files') return []
  const compose = manifest.compose
  const values = compose?.files ?? ['compose.yaml']
  const files = Array.isArray(values) ? values.flatMap((file, index) =>
    typeof file === 'string' && file ? [{ path: `compose.files[${index}]`, file }] : []) : []
  if (typeof compose?.env_file === 'string' && compose.env_file.trim()) {
    files.push({ path: 'compose.env_file', file: compose.env_file })
  }
  return files
}

function validatePathSources(
  service: ServiceManifest,
  sources: PathSource[],
  issues: ValidationIssue[],
  allIds: Set<string>,
  directory: string,
): void {
  const composeControls = composeControlFiles(service).map(({ file }) => servicePath(file, directory))
  sources.forEach((source, index) => {
    const path = `sources.paths[${index}]`
    if (!requiredString(issues, source.id, `${path}.id`) || !SAFE_ID.test(source.id)) {
      issues.push(issue(`${path}.id`, '只能使用英數、.、_、-，且不能是路徑'))
    } else if (allIds.has(source.id)) {
      issues.push(issue(`${path}.id`, 'source id 不可重複'))
    } else allIds.add(source.id)
    const hasPath = requiredString(issues, source.path, `${path}.path`)
    if (source.include !== undefined
        && (!Array.isArray(source.include) || !source.include.length
          || source.include.some((item) => typeof item !== 'string' || !item))) {
      issues.push(issue(`${path}.include`, '必須是非空字串陣列'))
    }
    if (source.exclude !== undefined
        && (!Array.isArray(source.exclude)
          || source.exclude.some((item) => typeof item !== 'string'))) {
      issues.push(issue(`${path}.exclude`, '必須是字串陣列'))
    }
    if (!hasPath) return
    const target = servicePath(source.path, directory)
    const manifestTarget = servicePath('backup.yaml', directory)
    if (pathsOverlap(target, manifestTarget)) {
      issues.push(issue(path, 'path source 不可涵蓋受保護的 backup.yaml'))
    }
    if (composeControls.some((control) => target !== control && pathsOverlap(target, control))) {
      issues.push(issue(path, '一般 path source 不可涵蓋 Compose 控制檔'))
    }
    for (let previous = 0; previous < index; previous += 1) {
      const previousSourcePath = sources[previous].path
      if (typeof previousSourcePath !== 'string' || !previousSourcePath) continue
      const previousPath = servicePath(previousSourcePath, directory)
      if (pathsOverlap(target, previousPath)) {
        issues.push(issue(path, 'path source 不可重複或互相重疊'))
      }
    }
  })
}

function validateService(service: ServiceManifest, directory: string): ValidationIssue[] {
  const issues: ValidationIssue[] = []
  if (service.version !== 1) issues.push(issue('version', '目前只支援 version: 1'))
  if (!requiredString(issues, service.service, 'service') || !SAFE_ID.test(service.service)) {
    issues.push(issue('service', '只能使用英數、.、_、-'))
  }
  if (service.name !== undefined && !DISPLAY_NAME.test(service.name)) {
    issues.push(issue('name', '只能使用安全字元，單字間限一個半形空白'))
  }
  if (service.enabled !== undefined && typeof service.enabled !== 'boolean') {
    issues.push(issue('enabled', '必須是布林值'))
  }
  if (!service.schedule || typeof service.schedule !== 'object') {
    issues.push(issue('schedule', '必須提供排程設定'))
  } else if (service.schedule.enabled !== false) {
    const cron = service.schedule.cron
    if (!requiredString(issues, cron, 'schedule.cron')
        || !isValidCron(cron)) {
      issues.push(issue('schedule.cron', '必須是可執行的標準五欄 Cron'))
    }
    for (const key of ['retry_after', 'max_lateness'] as const) {
      const value = service.schedule[key]
      if (value !== undefined && !DURATION.test(value)) {
        issues.push(issue(`schedule.${key}`, '格式必須為正整數加 m、h、d 或 w'))
      }
    }
  }
  if (!service.retention || typeof service.retention !== 'object') {
    issues.push(issue('retention', '至少需要一項保留規則'))
  } else {
    let positive = false
    RETENTION_FIELDS.forEach((key) => {
      const value = service.retention[key]
      if (value === undefined) return
      if (!Number.isInteger(value) || value < 0) {
        issues.push(issue(`retention.${key}`, '必須是大於等於 0 的整數'))
      } else if (value > 0) positive = true
    })
    if (!positive) issues.push(issue('retention', '至少一項保留數量必須大於 0'))
  }
  const consistency = service.consistency ?? { mode: 'stop' as const }
  if (consistency.mode === 'files' && service.compose !== undefined) {
    issues.push(issue('compose', '純檔案模式不可設定 Docker Compose'))
  } else if (service.compose) {
    if (!Array.isArray(service.compose.files) || !service.compose.files.length
        || service.compose.files.some((file) => typeof file !== 'string' || !file)) {
      issues.push(issue('compose.files', '至少需要一個非空 Compose 檔名'))
    }
  }
  if (!['stop', 'hooks', 'external', 'live', 'snapshot', 'files'].includes(consistency.mode)) {
    issues.push(issue('consistency.mode', '不支援的備份模式'))
  }
  if (consistency.timeout !== undefined
      && (!Number.isInteger(consistency.timeout) || consistency.timeout <= 0)) {
    issues.push(issue('consistency.timeout', '必須是大於 0 的整數'))
  }
  for (const key of ['before', 'after'] as const) {
    const hooks = consistency[key]
    if (hooks !== undefined
        && (!Array.isArray(hooks)
          || hooks.some((hook) => typeof hook !== 'string' || !hook))) {
      issues.push(issue(`consistency.${key}`, '必須是非空字串陣列'))
    }
  }
  if (consistency.mode !== 'hooks'
      && ((consistency.before?.length ?? 0) || (consistency.after?.length ?? 0))) {
    issues.push(issue('consistency', 'before/after hooks 只能用於 hooks 模式'))
  }
  const actionNames = new Set<string>()
  for (const operation of ['backup', 'restore'] as const) {
    for (const phase of [
      'before', 'after', 'finally', 'on_success', 'on_failure',
    ] as const) {
      ;(service.actions?.[operation]?.[phase] ?? []).forEach((action, index) => {
        const path = `actions.${operation}.${phase}[${index}]`
        validateAction(action, path, issues)
        if (actionNames.has(action.name)) {
          issues.push(issue(`${path}.name`, 'action name 必須跨操作與 phase 唯一'))
        }
        actionNames.add(action.name)
      })
    }
  }
  const allIds = new Set<string>()
  validatePathSources(service, service.sources?.paths ?? [], issues, allIds, directory)
  if (consistency.mode === 'files' && (service.sources?.volumes.length ?? 0) > 0) {
    issues.push(issue('sources.volumes', '純檔案模式不可設定 Docker volumes'))
  }
  const volumeTargets = new Set<string>()
  ;(service.sources?.volumes ?? []).forEach((source, index) => {
    const path = `sources.volumes[${index}]`
    if (!requiredString(issues, source.id, `${path}.id`) || !SAFE_ID.test(source.id)) {
      issues.push(issue(`${path}.id`, '只能使用英數、.、_、-'))
    } else if (allIds.has(source.id)) {
      issues.push(issue(`${path}.id`, 'source id 不可重複'))
    } else allIds.add(source.id)
    const targets = [source.name, source.compose_volume].filter(Boolean)
    if (targets.length !== 1) {
      issues.push(issue(path, 'name 與 compose_volume 必須擇一設定'))
    } else {
      const field = source.name ? 'name' : 'compose_volume'
      const value = source[field]!
      const target = `${field}\0${value}`
      if (volumeTargets.has(target)) {
        issues.push(issue(`${path}.${field}`, 'Docker volume target 不可重複'))
      } else {
        volumeTargets.add(target)
      }
    }
    if (source.name && !VOLUME_NAME.test(source.name)) {
      issues.push(issue(`${path}.name`, '不是安全的 Docker volume 名稱'))
    }
  })
  return issues
}

export function validateDocument(document: EditorDocument, directory = '/service-root'): ValidationIssue[] {
  return document.kind === 'global'
    ? validateGlobal(document.value)
    : validateService(document.value, directory)
}
