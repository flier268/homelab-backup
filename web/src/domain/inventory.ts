import type {
  InventoryChoice,
  InventoryEntry,
  InventoryEntryType,
  PathSource,
  ServiceManifest,
  ValidationIssue,
  SourceGroup,
} from './types'
import { composeControlFiles, normalizePath, pathsOverlap, servicePath } from './validation'

// Run in the service directory. Prints versioned JSON Lines (the same format
// the former inline python3 command wrote to homelab-backup-inventory.jsonl).
export const INVENTORY_COMMAND = 'backupctl inventory'

const ENTRY_TYPES = new Set<InventoryEntryType>(['file', 'directory', 'symlink'])

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function isSafeRelativePath(path: string): boolean {
  if (!path || path.startsWith('/') || path.includes('\0')) return false
  const parts = path.split('/')
  return parts.every((part) => part !== '' && part !== '.' && part !== '..')
}

export function parseInventory(source: string): InventoryEntry[] {
  const lines = source.split(/\r?\n/).filter((line) => line.trim())
  if (!lines.length) throw new Error('清單是空的。')
  let header: unknown
  try {
    header = JSON.parse(lines[0])
  } catch {
    throw new Error('第 1 行不是有效的 inventory JSON 標頭。')
  }
  if (!isRecord(header)
      || header.format !== 'homelab-backup-inventory'
      || header.version !== 1
      || header.root !== '.') {
    throw new Error('不支援的 inventory 格式、版本或 root。')
  }
  const seen = new Set<string>()
  return lines.slice(1).map((line, index) => {
    let entry: unknown
    try {
      entry = JSON.parse(line)
    } catch {
      throw new Error(`第 ${index + 2} 行不是有效 JSON。`)
    }
    if (!isRecord(entry)
        || typeof entry.path !== 'string'
        || !isSafeRelativePath(entry.path)
        || typeof entry.type !== 'string'
        || !ENTRY_TYPES.has(entry.type as InventoryEntryType)) {
      throw new Error(`第 ${index + 2} 行包含不安全路徑或未知類型。`)
    }
    if (seen.has(entry.path)) throw new Error(`路徑重複：${entry.path}`)
    seen.add(entry.path)
    return { path: entry.path, type: entry.type as InventoryEntryType }
  })
}

export function relativeToRoot(path: string, root: string): string | null {
  if (root === '.') return path.startsWith('/') ? null : path
  if (path === root) return ''
  return path.startsWith(`${root}/`) ? path.slice(root.length + 1) : null
}

function patternFor(entry: InventoryEntry, relative: string): string {
  return entry.type === 'directory' ? `${relative}/**` : relative
}

/** Use inventory-relative paths for items inside the scanned directory. */
export function inventoryPath(path: string, directory: string): string {
  if (!directory) return normalizePath(path)
  const absolute = servicePath(path, directory)
  return absolute === directory ? '.'
    : absolute.startsWith(`${directory}/`) ? absolute.slice(directory.length + 1)
      : absolute
}

/** Project a manifest's current path sources onto the paths in a listing. */
export function groupPathSources(sources: PathSource[], entries: InventoryEntry[], directory = '') {
  const choices: Record<string, InventoryChoice> = Object.create(null)
  const groups = sources.map((source, index): SourceGroup => {
    const root = inventoryPath(source.path, directory)
    const key = `source-${index}`
    const group: SourceGroup = { key, id: source.id, root: source.path, required: source.required !== false }
    const byPattern = new Map<string, string>()
    for (const entry of entries) {
      const relative = relativeToRoot(entry.path, root)
      if (relative !== null && relative !== '') byPattern.set(patternFor(entry, relative), entry.path)
    }
    const assign = (pattern: string, state: 'include' | 'exclude') => {
      const path = byPattern.get(pattern)
      if (path === undefined || choices[path]) return true
      choices[path] = { state, groupKey: key }
      return false
    }
    group.exclude = source.exclude?.filter((pattern) => assign(pattern, 'exclude'))
    group.include = source.include?.filter((pattern) => assign(pattern, 'include'))
    if (!source.include?.length) {
      if (entries.some((entry) => entry.path === root) && !choices[root]) choices[root] = { state: 'include', groupKey: key }
      else group.wholeRoot = true
    }
    return group
  })
  return { groups, choices }
}

function sourceWithRules(group: SourceGroup, path: string, include: string[], exclude: string[]): PathSource {
  const source: PathSource = { id: group.id, path, required: group.required }
  if (include.length) source.include = [...new Set(include)].sort()
  if (exclude.length) source.exclude = [...new Set(exclude)].sort()
  return source
}

export function buildPathSources(
  groups: SourceGroup[],
  entries: InventoryEntry[],
  choices: Record<string, InventoryChoice>,
  { controls = ['backup.yaml'], reservedIds = [], directory = '' }: {
    controls?: string[]
    reservedIds?: string[]
    directory?: string
  } = {},
): PathSource[] {
  const protectedPaths = controls.map((path) => inventoryPath(path, directory))
  const usedIds = new Set([...groups.map((group) => group.id), ...reservedIds])
  return groups.flatMap((group) => {
    const assigned = entries.filter((entry) => choices[entry.path]?.groupKey === group.key)
    const included = assigned.filter((entry) => choices[entry.path].state === 'include' && entry.path !== 'backup.yaml')
    const excluded = assigned.filter((entry) => choices[entry.path].state === 'exclude')
    const root = inventoryPath(group.root, directory)
    const containsControl = protectedPaths.some((path) =>
      path !== root && relativeToRoot(path, root) !== null)
    const wholeRoot = group.wholeRoot || included.some((entry) => entry.path === root)
    if (containsControl) {
      if (wholeRoot || group.include?.length || group.exclude?.length) {
        throw new Error(`群組 ${group.id} 的來源包含受保護的設定檔。請選擇個別檔案，或將來源限制在資料子目錄。`)
      }
      const roots = included.filter((entry) =>
        !included.some((parent) => parent.type === 'directory' && entry.path.startsWith(`${parent.path}/`))
        && !excluded.some((parent) => relativeToRoot(entry.path, parent.path) !== null))
      return roots.map((entry, index) => {
        if (protectedPaths.some((path) => path !== entry.path && pathsOverlap(path, entry.path))) {
          throw new Error(`${entry.path} 包含受保護的設定檔，請選擇更精確的路徑。`)
        }
        let id = group.id
        if (index > 0) {
          let suffix = index + 1
          while (usedIds.has(`${group.id}-${suffix}`)) suffix += 1
          id = `${group.id}-${suffix}`
          usedIds.add(id)
        }
        const exclude = excluded.flatMap((item) => {
          const relative = relativeToRoot(item.path, entry.path)
          return relative ? [patternFor(item, relative)] : []
        })
        return sourceWithRules({ ...group, id }, entry.path, [], exclude)
      })
    }
    if (root === 'backup.yaml' || (!wholeRoot && !group.include?.length && !included.length)) return []
    const rules = (items: InventoryEntry[], rootPattern: string) => items.flatMap((entry) => {
      const relative = relativeToRoot(entry.path, root)
      if (relative === null) return []
      return relative ? [patternFor(entry, relative)] : rootPattern ? [rootPattern] : []
    })
    return [sourceWithRules(
      group,
      group.root,
      wholeRoot ? [] : [...(group.include ?? []), ...rules(included, '')],
      [...(group.exclude ?? []), ...rules(excluded, '**')],
    )]
  })
}

export function composeInventoryIssues(
  manifest: ServiceManifest,
  directory: string,
  entries: InventoryEntry[] | null,
): ValidationIssue[] {
  if (!entries || manifest.consistency?.mode === 'files') return []
  if (!directory.startsWith('/')) return []
  const files = new Set(entries.filter((entry) => entry.type === 'file').map((entry) => entry.path))
  return composeControlFiles(manifest).flatMap(({ file, path }) => {
    if (!file) return []
    const relative = inventoryPath(file, directory)
    // The inventory only describes the service directory. The save API
    // verifies all control files, including paths elsewhere on the host.
    if (relative.startsWith('/') || files.has(relative)) return []
    return [{ path, message: `找不到一般檔案：${file}` }]
  })
}
