// Suggestions from a service's Compose files (internal/web/compose.go).

import type { ComposeSummary } from '../api/types'
import { createServiceManifest } from './defaults'
import type { ServiceManifest, SourcesConfig } from './types'
import { composeControlFiles, pathsOverlap, SAFE_ID, servicePath } from './validation'

const SKIP_REASONS: Record<string, string> = {
  anonymous: '匿名 volume，無法備份；請改用具名 volume',
  control: '包含 backup.yaml 或 Compose 控制檔，請改選子目錄',
  missing: '路徑不存在',
  outside: '位於服務目錄外，需要時請手動加入',
  profile: '屬於未啟用的 profile',
  special: '是符號連結或特殊檔案',
  unparsed: '不會解析，請自行確認其中的來源',
  variable: '含有無法解析的變數',
}

export function skippedText(item: ComposeSummary['skipped'][number]): string {
  return `${item.value}：${SKIP_REASONS[item.reason] ?? item.reason}`
}

function safeId(value: string, fallback: string): string {
  const id = value.replace(/[^A-Za-z0-9_.-]+/g, '-').replace(/^[^A-Za-z0-9]+|-+$/g, '')
  return SAFE_ID.test(id) ? id : fallback
}

/**
 * config: a file directly in the service directory, *.env, or anything
 * with "config" in its path. Everything else is data.
 */
export function pathCategory({ path, file }: Pick<ComposeSummary['paths'][number], 'path' | 'file'>): 'config' | 'data' {
  return (file && !path.includes('/')) || /\.env$|config/i.test(path) ? 'config' : 'data'
}

/**
 * The control files, paths and volumes of the Compose project that the
 * manifest does not back up yet. Anything overlapping an existing path
 * source is left out: the operator already decided about it. Path sources
 * are named by category (compose, config, data). With several configs or
 * data paths each is CATEGORY-OWNER: the Docker service using it, or the
 * manifest's service ID for the project's env file and paths no single
 * service owns. An owner with several gets the file name too. IDs already
 * taken get a number.
 */
export function missingComposeSources(
  manifest: ServiceManifest,
  compose: ComposeSummary,
  directory: string,
): SourcesConfig {
  const { paths = [], volumes = [] } = manifest.sources ?? {}
  const ids = new Set([...paths, ...volumes].map((source) => source.id))
  const targets = paths.map((source) => servicePath(source.path, directory))
  const added: SourcesConfig = { paths: [], volumes: [] }
  const uniqueId = (value: string, fallback: string): string => {
    const base = safeId(value, fallback)
    let id = base
    for (let n = 2; ids.has(id); n += 1) id = `${base}-${n}`
    ids.add(id)
    return id
  }
  const addPath = (path: string, id: string): void => {
    const target = servicePath(path, directory)
    if (targets.some((existing) => pathsOverlap(existing, target))) return
    targets.push(target)
    added.paths.push({ id: uniqueId(id, 'path'), path, required: true })
  }
  const controls = composeControlFiles(manifest)
  const isEnv = ({ path }: { path: string }) => path === 'compose.env_file'
  controls.filter((control) => !isEnv(control)).forEach(({ file }) => addPath(file, 'compose'))
  const envFiles = controls.filter(isEnv).map(({ file }) => ({ path: file, services: [] as string[] }))
  for (const category of ['config', 'data'] as const) {
    const items = [
      ...(category === 'config' ? envFiles : []),
      ...compose.paths.filter((item) => pathCategory(item) === category),
    ].map(({ path, services }) => ({ path, owner: services.length === 1 ? services[0] : manifest.service }))
    const named = paths.filter(({ id }) => id === category || id.startsWith(`${category}-`))
    const several = new Set([...named, ...items].map(({ path }) => servicePath(path, directory))).size > 1
    for (const { path, owner } of items) {
      const shared = items.filter((item) => item.owner === owner).length > 1
      const name = path.split('/').at(-1)!.replace(/^\.+/, '')
      addPath(path, !several ? category : `${category}-${owner}${shared ? `-${name}` : ''}`)
    }
  }
  for (const { key, name } of compose.volumes) {
    if (volumes.some((volume) => (name ? volume.name === name : volume.compose_volume === key))) continue
    added.volumes.push({
      id: uniqueId(key, 'volume'),
      ...(name ? { name } : { compose_volume: key }),
      required: true,
    })
  }
  return added
}

/** A new backup.yaml for the Compose project in the directory. */
export function manifestFromCompose(dir: string, directory: string, compose: ComposeSummary): ServiceManifest {
  const manifest = createServiceManifest()
  manifest.service = safeId(dir.split('/').at(-1) ?? '', manifest.service)
  if (!compose.files.length) return manifest
  manifest.compose = { files: [...compose.files] }
  if (compose.env_file) manifest.compose.env_file = compose.env_file
  manifest.sources = { paths: [], volumes: [] }
  manifest.sources = missingComposeSources(manifest, compose, directory)
  return manifest
}
