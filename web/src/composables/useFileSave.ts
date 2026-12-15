// Saving the editor's document to the server: If-Match, and what to do
// when the save fails (412 stale, 422 invalid, 409 lock held).

import { ref, type Ref } from 'vue'
import type { FileDoc } from '../api/types'
import {
  classifySaveError,
  loadFile,
  saveFile,
  waitForLockFree,
  type FileTarget,
  type SaveFailure,
} from '../domain/files'

/** The server file the editor's document was loaded from. */
export interface ServerSource {
  target: FileTarget
  /** If-Match for the next write. */
  etag: string
  /** The server's text at etag (with its comments). */
  content: string
  exists: boolean
  /** The editor's YAML right after loading (for "unsaved changes"). */
  baseline: string
}

export interface FileSaveDeps {
  load: typeof loadFile
  save: typeof saveFile
  wait: (cancelled: () => boolean) => Promise<boolean>
  /**
   * Merges the server's current version into the draft (and the source)
   * and returns the fields both sides changed. Without it the draft stays
   * as it is after a 412.
   */
  merge?: (doc: FileDoc) => string[]
}

const defaults: FileSaveDeps = {
  load: loadFile,
  save: saveFile,
  wait: (cancelled) => waitForLockFree(15_000, { cancelled }),
}

export function useFileSave(
  source: Ref<ServerSource | null>,
  yaml: Ref<string>,
  deps: Partial<FileSaveDeps> = {},
) {
  const d = { ...defaults, ...deps }
  const failure = ref<SaveFailure | null>(null)
  const saving = ref(false)
  const waiting = ref(false)
  /** Fields the draft and the server both changed (the draft's value is kept). */
  const conflicts = ref<string[]>([])
  let cancelWait = false

  function adopt(doc: FileDoc): void {
    if (!source.value) return
    source.value = {
      ...source.value,
      etag: doc.etag,
      content: doc.content,
      exists: doc.exists,
      baseline: yaml.value,
    }
  }

  /** Writes the current YAML with the source's If-Match; true on success. */
  async function save(): Promise<boolean> {
    const s = source.value
    if (!s) return false
    saving.value = true
    failure.value = null
    try {
      adopt(await d.save(s.target, yaml.value, s.etag))
      conflicts.value = []
      return true
    } catch (error) {
      failure.value = classifySaveError(error)
      return false
    } finally {
      saving.value = false
    }
  }

  /**
   * After a 412: takes the server's current version as the base (so the
   * diff shows what the draft changes in it) and keeps the draft, merged
   * with that version when the document supports it.
   */
  async function rebase(): Promise<void> {
    const s = source.value
    if (!s) return
    const doc = await d.load(s.target)
    conflicts.value = []
    if (d.merge && doc.exists) conflicts.value = d.merge(doc)
    else source.value = { ...s, etag: doc.etag, content: doc.content, exists: doc.exists }
    failure.value = null
  }

  /** After a 409: waits for the global lock, then saves with the same If-Match. */
  async function saveWhenUnlocked(): Promise<boolean> {
    waiting.value = true
    cancelWait = false
    try {
      const free = await d.wait(() => cancelWait)
      if (!free) return false
      return await save()
    } finally {
      waiting.value = false
    }
  }

  function stopWaiting(): void {
    cancelWait = true
  }

  return { failure, saving, waiting, conflicts, save, rebase, saveWhenUnlocked, stopWaiting }
}
