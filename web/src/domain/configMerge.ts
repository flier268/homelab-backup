// A three-way merge of config.yaml for the editor: another tab, the
// notifications page or the CLI may save the file while a draft is open.

import type { GlobalConfig } from './types'

const managedElsewhere = ['alert.webhooks', 'alert.notify_url_file']

type Mapping = Record<string, unknown>

function isMapping(value: unknown): value is Mapping {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function same(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((v, i) => same(v, b[i]))
  if (isMapping(a) && isMapping(b)) {
    const keys = new Set([...Object.keys(a), ...Object.keys(b)])
    return [...keys].every((key) => same(a[key], b[key]))
  }
  return a === b
}

/**
 * Merges mine (the draft) and theirs (the server's current version), both
 * made from base. A field only one side changed gets that side's value;
 * one that both changed differently keeps mine and is listed in conflicts.
 * The notifications page's settings (managedElsewhere) are always theirs:
 * the editor does not edit them.
 */
export function mergeGlobalConfig(
  base: GlobalConfig | null,
  mine: GlobalConfig,
  theirs: GlobalConfig,
): { value: GlobalConfig; conflicts: string[] } {
  const conflicts: string[] = []

  function merge(b: Mapping, m: Mapping, t: Mapping, prefix: string): Mapping {
    const out: Mapping = {}
    for (const key of new Set([...Object.keys(t), ...Object.keys(m)])) {
      const path = prefix + key
      let value: unknown
      if (managedElsewhere.includes(path)) value = t[key]
      else if ([b[key], m[key], t[key]].some(isMapping)) {
        const section = (v: unknown): Mapping => (isMapping(v) ? v : {})
        const merged = merge(section(b[key]), section(m[key]), section(t[key]), `${path}.`)
        value = Object.keys(merged).length ? merged : undefined
      } else if (same(m[key], b[key]) || same(m[key], t[key])) value = t[key]
      else {
        value = m[key]
        if (!same(t[key], b[key])) conflicts.push(path)
      }
      if (value !== undefined) out[key] = value
    }
    return out
  }

  const value = merge(
    (base ?? {}) as unknown as Mapping, mine as unknown as Mapping, theirs as unknown as Mapping, '',
  )
  return { value: value as unknown as GlobalConfig, conflicts }
}
