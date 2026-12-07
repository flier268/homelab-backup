import { computed, ref, type ComputedRef } from 'vue'
import type { FileDoc } from '../api/types'
import type { FileTarget } from '../domain/files'
import type { ServerSource } from './useFileSave'
import { manifestFromCompose } from '../domain/compose'
import { createGlobalConfig, createServiceManifest } from '../domain/defaults'
import type { DocumentKind, EditorDocument } from '../domain/types'
import { validateDocument } from '../domain/validation'
import {
  hasLegacyActionSyntax,
  parseEditorDocument,
  serializeEditorDocument,
} from '../domain/yaml'

export function useEditorWorkspace(directory?: ComputedRef<string | undefined>) {
  const document = ref<EditorDocument>({
    kind: 'service',
    value: createServiceManifest(),
  })
  const importError = ref('')
  const importWarning = ref('')
  const issues = computed(() => validateDocument(document.value, directory?.value))
  const yaml = computed(() => serializeEditorDocument(document.value))
  /** The server file being edited; null for a local draft. */
  const opened = ref<ServerSource | null>(null)
  const dirty = computed(() => opened.value !== null && yaml.value !== opened.value.baseline)

  function create(kind: DocumentKind): void {
    opened.value = null
    importError.value = ''
    importWarning.value = ''
    document.value = kind === 'global'
      ? { kind, value: createGlobalConfig() }
      : { kind, value: createServiceManifest() }
  }

  function importYaml(source: string, expectedKind?: DocumentKind): void {
    importError.value = ''
    importWarning.value = ''
    const legacyActions = hasLegacyActionSyntax(source)
    try {
      const parsed = parseEditorDocument(source)
      if (expectedKind && parsed.kind !== expectedKind) {
        throw new Error(`此檔案不是${expectedKind === 'global' ? '全域' : '服務'}設定。`)
      }
      document.value = parsed
      if (legacyActions) {
        importWarning.value = (
          '已將舊版 actions／consistency hooks 轉成 actions.backup；'
          + '請檢查由 consistency.timeout 帶入的 action timeout。'
        )
      }
    } catch (error) {
      importWarning.value = ''
      importError.value = error instanceof Error ? error.message : String(error)
      throw error
    }
  }

  /**
   * Opens a server file. A file that does not exist yet starts from the
   * defaults and the directory's Compose files; saving creates it. Throws when the text cannot be parsed.
   */
  function loadFromServer(target: FileTarget, doc: FileDoc): void {
    const kind: DocumentKind = target.kind
    if (doc.exists) {
      importYaml(doc.content, kind)
    } else {
      create(kind)
      if (target.kind === 'service' && doc.compose) {
        const directory = doc.path.slice(0, doc.path.lastIndexOf('/'))
        document.value = { kind: 'service', value: manifestFromCompose(target.dir, directory, doc.compose) }
      }
    }
    opened.value = {
      target,
      etag: doc.etag,
      content: doc.content,
      exists: doc.exists,
      baseline: yaml.value,
    }
  }

  return {
    document, importError, importWarning, issues, yaml, source: opened, dirty,
    create, importYaml, loadFromServer,
  }
}
