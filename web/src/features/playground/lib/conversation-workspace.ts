/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { isAxiosError } from 'axios'

import { getServerErrorStatus } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import type { ModelCapability } from '../compression-api'
import { segmentsSupported } from '../conversation-segments'
import {
  applyConversationPatch,
  changedDocumentKeys,
  deleteConversation,
  getConversation,
  importConversation,
  isConversationPatch,
  parseConversation,
  patchConversation,
  writeConversation,
  writeConversationSegments,
  type ConversationDocument,
  type ConversationPatch,
  type ConversationWrite,
  type SavedConversation,
} from '../conversations-api'
import { CompressionCoordinator } from './compression-coordinator'
import { validCompression } from './context-compression'
import type {
  ConversationEntry,
  OpenHint,
  WorkspaceSnapshot,
} from './conversation-entry'
import {
  conversationTitleSource,
  generateConversationTitle,
} from './conversation-title'
import { interruptMessages } from './message/conversation-message-utils'
import { getMessageContent } from './message/message-utils'
import { PendingCache } from './storage/pending-cache'
import {
  clearImportedSource,
  readLegacySource,
} from './storage/pending-conversations'

export type {
  ConversationEntry,
  OpenHint,
  OpenProgress,
  WorkspaceSnapshot,
} from './conversation-entry'

/**
 * What a failed save needs before it can succeed. A conflict or a deletion
 * elsewhere waits for the user; a rejected write (too large, invalid) waits
 * for the document to change; a network or server failure is retried.
 */
export function saveErrorKind(
  error: unknown
): 'conflict' | 'rejected' | 'transient' {
  const status = getServerErrorStatus(error)
  if (status === 404 || status === 409) return 'conflict'
  if (status !== undefined) return status >= 500 ? 'transient' : 'rejected'
  return isAxiosError(error) ? 'transient' : 'rejected'
}

export function interruptedDocument(
  document: ConversationDocument
): ConversationDocument {
  if (!isGenerating(document)) return document
  return { ...document, messages: interruptMessages(document.messages) }
}

export function isGeneratingDocument(document: ConversationDocument): boolean {
  return document.messages.some(
    (message) => message.status === 'loading' || message.status === 'streaming'
  )
}
const isGenerating = isGeneratingDocument

// Only the input draft differs: nothing a later reader depends on changed.
function isDraftOnlyChange(
  previous: SavedConversation,
  next: SavedConversation
): boolean {
  return (
    previous.title === next.title &&
    changedDocumentKeys(previous.document, next.document).every(
      (key) => key === 'draft'
    )
  )
}

// What a save has to send: the whole document for a new conversation or
// when the server's copy is unknown, otherwise only the fields that differ
// and the messages from the first one that changed, or nothing when the two
// already agree. Messages are replaced, never edited in place, so a message
// object shared with the saved copy is unchanged.
function describeWrite(
  entry: ConversationEntry
): ConversationWrite | ConversationPatch | undefined {
  const row = entry.row
  const saved = entry.saved
  const operation_id = crypto.randomUUID()
  if (!row.id || !saved) {
    return {
      operation_id,
      revision: row.revision,
      title: row.title,
      document: row.document,
    }
  }
  const patch: Record<string, unknown> = {}
  for (const key of changedDocumentKeys(saved.document, row.document)) {
    if (key !== 'messages') patch[key] = row.document[key] ?? null
  }
  const before = saved.document.messages
  const after = row.document.messages
  let keep = 0
  while (
    keep < before.length &&
    keep < after.length &&
    before[keep] === after[keep]
  ) {
    keep++
  }
  const messages =
    keep === before.length && keep === after.length
      ? undefined
      : { keep, append: after.slice(keep) }
  const title = row.title === saved.title ? undefined : row.title
  if (!Object.keys(patch).length && title === undefined && !messages) {
    return undefined
  }
  return {
    operation_id,
    revision: row.revision,
    title,
    patch: patch as ConversationPatch['patch'],
    messages,
  }
}

export class ConversationWorkspace {
  private snapshot: WorkspaceSnapshot = { entries: {}, ready: false }
  private listeners = new Set<() => void>()
  private controller = new AbortController()
  private timer: ReturnType<typeof setTimeout> | undefined
  private taskQueue: Promise<unknown> = Promise.resolve()
  private stopped = false
  private stopHandlers = new Map<string, () => void>()
  private unsubscribeAuth?: () => void
  private mounts = 0
  private initialization?: Promise<void>
  private retryAfter = 0
  private lastScheduled = ''
  private opening = new Map<number, Promise<string | undefined>>()
  private titleRequests = new Map<string, AbortController>()
  private readonly pendingCache: PendingCache
  private readonly compression: CompressionCoordinator
  constructor(
    readonly owner: number,
    private onSaved: (row?: SavedConversation) => void
  ) {
    this.pendingCache = new PendingCache(
      owner,
      () => this.isActive(),
      (error) => this.publish({ cacheError: error })
    )
    this.compression = new CompressionCoordinator({
      isActive: () => this.isActive(),
      getEntry: (key) => this.snapshot.entries[key],
      setEntry: (entry) => this.setEntry(entry),
      update: (key, updater) => this.update(key, updater),
      flush: (key) => this.flush(key),
      cancelTitle: (key) => this.cancelTitle(key),
      signal: this.controller.signal,
    })
  }
  attach() {
    this.mounts += 1
    this.unsubscribeAuth ??= useAuthStore.subscribe((state) => {
      if (state.auth.user?.id !== this.owner) this.dispose()
    })
    this.initialization ??= this.initialize()
    return () => {
      this.mounts -= 1
      queueMicrotask(() => {
        if (!this.mounts) this.dispose()
      })
    }
  }
  getSnapshot = () => this.snapshot
  subscribe = (listener: () => void) => {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }
  isActive = () =>
    !this.stopped && useAuthStore.getState().auth.user?.id === this.owner
  private publish(patch: Partial<WorkspaceSnapshot>) {
    this.snapshot = { ...this.snapshot, ...patch }
    for (const listener of this.listeners) listener()
  }
  private setEntry(entry: ConversationEntry) {
    this.publish({ entries: { ...this.snapshot.entries, [entry.key]: entry } })
  }
  registerStop(key: string, stop: () => void) {
    this.stopHandlers.set(key, stop)
    return () => {
      this.stopHandlers.delete(key)
    }
  }
  async initialize() {
    try {
      const pending = await this.pendingCache.read()
      if (!this.isActive()) return
      for (const saved of pending) {
        if (!(await this.pendingCache.claim(saved.key))) continue
        const row = parseConversation(saved.row)
        this.setEntry({
          key: saved.key,
          row: { ...row, document: interruptedDocument(row.document) },
          localVersion: saved.localVersion + 1,
          dirty: true,
          saving: false,
          pending: saved.pending,
          pendingVersion: saved.pendingVersion,
        })
      }
      this.schedule()
    } catch (error: unknown) {
      if (this.isActive()) this.publish({ cacheError: error })
    }
    await this.migrate()
    if (this.isActive()) this.publish({ ready: true })
  }
  async migrate() {
    if (navigator.locks) {
      await navigator.locks.request('playground-legacy-import', () =>
        this.importLegacy()
      )
    } else await this.importLegacy()
  }
  private async importLegacy() {
    if (!this.isActive()) return
    this.publish({ migrationError: undefined })
    try {
      const source = readLegacySource(this.owner)
      if (!source) return
      const result = await importConversation(
        source,
        this.controller.signal,
        (migrationProgress) => {
          if (this.isActive()) this.publish({ migrationProgress })
        }
      )
      if (!this.isActive()) return
      clearImportedSource(this.owner, source)
      if (!result.deleted) await this.open(result.conversation_id)
      this.onSaved()
    } catch (error: unknown) {
      if (this.isActive()) this.publish({ migrationError: error })
    }
  }
  // Drops the legacy conversation this device still holds after the server
  // rejected it, so the page stops asking to import it on every visit.
  discardLegacy() {
    const source = readLegacySource(this.owner)
    if (source) clearImportedSource(this.owner, source)
    this.publish({ migrationError: undefined, migrationProgress: undefined })
  }
  open(
    id: number,
    reload = false,
    hint: OpenHint = {}
  ): Promise<string | undefined> {
    const opening = this.opening.get(id)
    if (opening) return opening
    const task = this.loadConversation(id, reload, hint).finally(() =>
      this.opening.delete(id)
    )
    this.opening.set(id, task)
    return task
  }
  private async loadConversation(
    id: number,
    reload: boolean,
    hint: OpenHint
  ): Promise<string | undefined> {
    if (!this.isActive()) return
    const existing = Object.values(this.snapshot.entries).find(
      (entry) => entry.row.id === id
    )
    if (existing && !reload) return existing.key
    if (existing) {
      this.cancelTitle(existing.key)
      this.stopHandlers.get(existing.key)?.()
    }
    if (reload) await this.taskQueue.catch(() => {})
    const archived = Boolean(hint.archived)
    const total = hint.bytes || undefined
    this.publish({ openProgress: { id, loaded: 0, total, archived } })
    const row = await getConversation(
      id,
      this.owner,
      this.controller.signal,
      (loaded) => {
        if (this.isActive() && this.snapshot.openProgress?.id === id) {
          this.publish({ openProgress: { id, loaded, total, archived } })
        }
      }
    ).finally(() => {
      if (this.isActive() && this.snapshot.openProgress?.id === id) {
        this.publish({ openProgress: undefined })
      }
    })
    if (!this.isActive()) return
    // Opening restored the archived conversation; the list shows it so.
    if (archived) this.onSaved(row)
    const key = existing?.key ?? crypto.randomUUID()
    if (!(await this.pendingCache.claim(key))) return
    const entry: ConversationEntry = {
      key,
      row: { ...row, document: interruptedDocument(row.document) },
      localVersion: 0,
      dirty: false,
      saving: false,
      saved: row,
    }
    // A reload discards pending edits only after fetching a valid replacement.
    this.setEntry(entry)
    await this.pendingCache.write(entry)
    return key
  }
  async create(
    document: ConversationDocument,
    title = '',
    save = true
  ): Promise<string | undefined> {
    if (!this.isActive()) return
    const key = crypto.randomUUID()
    if (!(await this.pendingCache.claim(key))) return
    const entry: ConversationEntry = {
      key,
      row: {
        id: 0,
        title,
        revision: 0,
        create_time: Date.now(),
        update_time: Date.now(),
        document: title ? { ...document, titleGeneration: 'manual' } : document,
      },
      localVersion: save ? 1 : 0,
      dirty: save,
      saving: false,
    }
    this.setEntry(entry)
    if (save) await this.flush(key)
    return this.isActive() ? key : undefined
  }
  update(key: string, update: (row: SavedConversation) => SavedConversation) {
    const previous = this.snapshot.entries[key]
    if (!this.isActive() || !previous) return
    const row = update(previous.row)
    if (row === previous.row) return
    if (
      row.document.compression &&
      row.document.messages !== previous.row.document.messages &&
      !validCompression(row.document)
    ) {
      row.document = { ...row.document, compression: undefined }
    }
    if (
      previous.row.document.messages.length &&
      !row.document.messages.length
    ) {
      this.cancelTitle(key)
    }
    if (!row.title && row.document.messages.length) {
      const first = row.document.messages.find(
        (message) => message.from === 'user'
      )
      row.title = [
        ...(first?.versions[0]?.content.trim().replaceAll(/\s+/g, ' ') ?? ''),
      ]
        .slice(0, 40)
        .join('')
    }
    const draftOnly =
      isDraftOnlyChange(previous.row, row) &&
      (!previous.dirty || !!previous.draftOnly)
    // A write the server rejected is worth trying again now that the document
    // differs; a conflict keeps waiting for the user and a transient failure
    // keeps its own retry schedule.
    const error =
      previous.error &&
      !draftOnly &&
      saveErrorKind(previous.error) === 'rejected'
        ? undefined
        : previous.error
    const entry = {
      ...previous,
      row,
      localVersion: previous.localVersion + 1,
      dirty: true,
      draftOnly,
      error,
    }
    this.setEntry(entry)
    const wasPending = isGenerating(previous.row.document)
    const isPending = isGenerating(row.document)
    if (wasPending && !isPending) {
      // A finished reply is kept at once; a save follows unless one failed.
      void this.pendingCache.write(entry)
      if (!entry.error) void this.flush(key)
      return
    }
    this.pendingCache.writeLater(key, () => this.snapshot.entries[key])
    // A reply in progress is saved once when it settles, and a draft rides
    // along with the next save; both stay in the local cache meanwhile, so
    // neither re-uploads the whole document every few seconds.
    if (!isPending && !draftOnly) this.schedule()
  }
  rename(key: string, title: string) {
    this.cancelTitle(key)
    this.update(key, (row) => ({
      ...row,
      title,
      document: { ...row.document, titleGeneration: 'manual' },
    }))
  }
  private cancelTitle(key: string) {
    this.titleRequests.get(key)?.abort()
    this.titleRequests.delete(key)
    const entry = this.snapshot.entries[key]
    if (entry?.titleGenerating) {
      this.setEntry({ ...entry, titleGenerating: false })
    }
  }
  cancelCompression(key: string) {
    this.compression.cancel(key)
  }
  compress(
    key: string,
    capability: ModelCapability,
    group?: string,
    signal?: AbortSignal
  ): Promise<boolean> {
    return this.compression.compress(key, capability, group, signal)
  }
  async generateTitle(key: string, retry = false): Promise<void> {
    const entry = this.snapshot.entries[key]
    if (
      !this.isActive() ||
      !entry ||
      entry.error ||
      this.titleRequests.has(key) ||
      this.compression.has(key)
    ) {
      return
    }
    const document = entry.row.document
    const state = document.titleGeneration
    if (!retry && state !== 'ready' && state !== 'awaiting_reply') return
    if (
      !document.config.model ||
      document.messages.some(
        (message) =>
          message.status === 'loading' || message.status === 'streaming'
      ) ||
      !conversationTitleSource(document)
    ) {
      return
    }
    if (
      !retry &&
      state === 'awaiting_reply' &&
      !document.messages.some(
        (message) =>
          message.from === 'assistant' &&
          message.status === 'complete' &&
          getMessageContent(message).trim()
      )
    ) {
      return
    }
    const controller = new AbortController()
    this.titleRequests.set(key, controller)
    this.setEntry({ ...entry, titleGenerating: true })
    // Save the attempt before making a paid request. A conflicting device loses
    // the revision check; a refreshed page offers retry instead of charging again.
    this.update(key, (row) => ({
      ...row,
      document: { ...row.document, titleGeneration: 'requested' },
    }))
    try {
      if (
        !(await this.flush(key)) ||
        this.titleRequests.get(key) !== controller
      ) {
        return
      }
      const title = await generateConversationTitle(
        document,
        AbortSignal.any([
          controller.signal,
          this.controller.signal,
          AbortSignal.timeout(90000),
        ])
      )
      if (!this.isActive() || this.titleRequests.get(key) !== controller) return
      this.update(key, (row) => ({
        ...row,
        title,
        document: { ...row.document, titleGeneration: 'generated' },
      }))
      await this.flush(key)
    } catch {
      if (!this.isActive() || this.titleRequests.get(key) !== controller) return
      this.update(key, (row) => ({
        ...row,
        document: { ...row.document, titleGeneration: 'failed' },
      }))
      await this.flush(key)
    } finally {
      if (this.titleRequests.get(key) === controller) this.cancelTitle(key)
    }
  }
  private schedule(delay = 0) {
    if (this.timer || !this.isActive()) return
    this.timer = setTimeout(
      () => {
        this.timer = undefined
        const now = Date.now()
        const entries = Object.values(this.snapshot.entries).filter(
          (entry) =>
            entry.dirty &&
            !entry.draftOnly &&
            !entry.saving &&
            !isGenerating(entry.row.document) &&
            (!entry.error || saveErrorKind(entry.error) === 'transient')
        )
        const due = entries.filter((entry) => (entry.retryAt ?? 0) <= now)
        const entry =
          due.find((item) => item.key !== this.lastScheduled) ?? due[0]
        if (entry) {
          this.lastScheduled = entry.key
          void this.flush(entry.key).finally(() => this.schedule())
          return
        }
        // Everything left is backing off; wake up when the first one is due.
        if (entries.length) {
          const next = Math.min(...entries.map((item) => item.retryAt ?? now))
          this.schedule(next - now)
        }
      },
      Math.max(2000, this.retryAfter - Date.now(), delay)
    )
  }
  // A conversation kept in cloud storage is saved whole, as segments the
  // browser uploads itself, so only changed segments travel; a patch is
  // applied to the copy it was built against first. Without that copy, or
  // where the browser cannot build segments, the server takes the change.
  private send(
    entry: ConversationEntry,
    write: ConversationWrite | ConversationPatch
  ) {
    const signal = this.controller.signal
    const base = entry.saved
    if (entry.row.id && entry.row.storage === 's3' && segmentsSupported()) {
      if (!isConversationPatch(write)) {
        return writeConversationSegments(
          entry.row.id,
          this.owner,
          write,
          signal
        )
      }
      if (base) {
        return writeConversationSegments(
          entry.row.id,
          this.owner,
          {
            operation_id: write.operation_id,
            revision: write.revision,
            title: write.title ?? base.title,
            document: applyConversationPatch(base.document, write),
          },
          signal
        )
      }
    }
    return isConversationPatch(write)
      ? patchConversation(entry.row.id, write, signal)
      : writeConversation(entry.row.id || null, write, signal)
  }
  flush(key: string): Promise<boolean> {
    const version = this.snapshot.entries[key]?.localVersion ?? 0
    const task = this.taskQueue
      .catch(() => {})
      .then(() => this.save(key, version))
    this.taskQueue = task
    return task
  }
  private async save(key: string, version: number): Promise<boolean> {
    let entry = this.snapshot.entries[key]
    if (!this.isActive() || !entry) return false
    if (!entry.dirty) return true
    if (Date.now() < this.retryAfter) {
      this.schedule()
      return false
    }
    const write = entry.pending ?? describeWrite(entry)
    if (!write) {
      // The server already holds this state; there is nothing to send.
      const clean = { ...entry, dirty: false, draftOnly: false }
      this.setEntry(clean)
      await this.pendingCache.write(clean)
      return true
    }
    const sentVersion = entry.pendingVersion ?? entry.localVersion
    // Once a save is requested the change is no longer local-only, so a
    // failed attempt is retried by the schedule like any other.
    entry = {
      ...entry,
      draftOnly: false,
      pending: write,
      pendingVersion: sentVersion,
      saving: true,
      error: undefined,
      retryAt: undefined,
    }
    this.setEntry(entry)
    await this.pendingCache.write(entry)
    if (!this.isActive() || !this.snapshot.entries[key]) return false
    try {
      const saved = await this.send(entry, write)
      const current = this.snapshot.entries[key]
      if (!this.isActive() || !current) return false
      const dirty = current.localVersion !== sentVersion
      // A patch is applied to the copy it was built against. A write replayed
      // from the device cache has no such copy, so the next save sends the
      // whole document instead of guessing what the server holds.
      const base = entry.saved?.document
      let sentDocument: ConversationDocument | undefined
      if (!isConversationPatch(write)) sentDocument = write.document
      else if (base) sentDocument = applyConversationPatch(base, write)
      const next = {
        ...current,
        row: {
          ...saved,
          title: current.row.title,
          document: current.row.document,
        },
        saved: sentDocument ? { ...saved, document: sentDocument } : undefined,
        dirty,
        draftOnly: false,
        saving: false,
        pending: undefined,
        pendingVersion: undefined,
        error: undefined,
        failures: undefined,
        retryAt: undefined,
      }
      this.setEntry(next)
      await this.pendingCache.write(next)
      this.onSaved(next.row)
      if (dirty && sentVersion < version) return this.save(key, version)
      if (dirty) this.schedule()
      return true
    } catch (error: unknown) {
      if (!this.isActive()) return false
      const current = this.snapshot.entries[key]
      if (!current) return false
      if (isAxiosError(error) && error.response?.status === 429) {
        const seconds = Number(error.response.headers['retry-after']) || 10
        this.retryAfter = Date.now() + Math.max(1, seconds) * 1000
        this.setEntry({ ...current, saving: false, error: undefined })
        this.schedule()
      } else {
        // A network or server failure is retried with a growing delay, up to
        // a minute, replaying the same operation so the server can deduplicate
        // an answer that was lost; the error stays visible meanwhile. A write
        // the server refused was never applied, so the next attempt sends the
        // document as it is by then rather than the refused one.
        const failures = (current.failures ?? 0) + 1
        const kind = saveErrorKind(error)
        const transient = kind === 'transient'
        this.setEntry({
          ...current,
          // A refused patch may rest on a stale idea of the server's copy;
          // the next attempt sends the whole document instead.
          saved:
            kind === 'rejected' && isConversationPatch(write)
              ? undefined
              : current.saved,
          saving: false,
          error,
          failures,
          retryAt: transient
            ? Date.now() + Math.min(60_000, 2000 * 2 ** (failures - 1))
            : undefined,
          pending: transient ? current.pending : undefined,
          pendingVersion: transient ? current.pendingVersion : undefined,
        })
        if (transient) this.schedule()
      }
      await this.pendingCache.write(this.snapshot.entries[key])
      return false
    }
  }
  async remove(key: string) {
    const entry = this.snapshot.entries[key]
    if (!this.isActive() || !entry) return
    this.cancelTitle(key)
    this.cancelCompression(key)
    this.stopHandlers.get(key)?.()
    // Join prior writes so an in-flight first create cannot become an orphan.
    await this.taskQueue.catch(() => {})
    if (!this.isActive()) return
    if (!this.snapshot.entries[key].row.id && !(await this.flush(key))) {
      throw (
        this.snapshot.entries[key].error ??
        new Error('Failed to save conversation')
      )
    }
    const latest = this.snapshot.entries[key]
    if (latest.row.id) {
      await deleteConversation(latest.row.id, this.controller.signal)
    }
    if (!this.isActive()) return
    const entries = { ...this.snapshot.entries }
    delete entries[key]
    this.publish({ entries })
    await this.pendingCache.write({ ...latest, dirty: false })
    this.pendingCache.release(key)
    this.onSaved()
  }
  dispose() {
    if (this.stopped) return
    for (const key of this.titleRequests.keys()) this.cancelTitle(key)
    this.compression.cancelAll()
    for (const stop of this.stopHandlers.values()) stop()
    for (const entry of Object.values(this.snapshot.entries)) {
      if (entry.dirty) {
        void this.pendingCache.write({
          ...entry,
          row: {
            ...entry.row,
            document: interruptedDocument(entry.row.document),
          },
        })
      }
    }
    this.stopped = true
    this.controller.abort()
    if (this.timer) clearTimeout(this.timer)
    this.unsubscribeAuth?.()
    this.pendingCache.dispose()
  }
}
