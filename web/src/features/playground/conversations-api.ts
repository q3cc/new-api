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
import { isAxiosError, type AxiosProgressEvent } from 'axios'
import { z } from 'zod'

import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import {
  compressionSchema,
  compressionSettingsSchema,
  type Compression,
  type CompressionSettings,
} from './compression-api'
import {
  CONVERSATION_SIZE_LIMIT_BYTES,
  DEFAULT_CONFIG,
  DEFAULT_PARAMETER_ENABLED,
  IMPORTED_CONVERSATION_TITLE,
} from './constants'
import {
  isSegmentListChanged,
  loadSegmentMessages,
  segmentsSupported,
  shouldSaveThroughServer,
  uploadSegmentMessages,
  type ConversationSegment,
} from './conversation-segments'
import {
  messagesSchema,
  parameterEnabledSchema,
  playgroundConfigSchema,
} from './lib/storage/storage-schema'
import type { Message, ParameterEnabled, PlaygroundConfig } from './types'

export type ConversationDocument = {
  messages: Message[]
  config: PlaygroundConfig
  parameterEnabled: ParameterEnabled
  draft: string
  compressionSettings?: CompressionSettings
  contextLimits?: Record<string, number>
  compression?: Compression
  compressionAttempt?: 'requested' | 'failed'
  titleGeneration?:
    | 'awaiting_reply'
    | 'ready'
    | 'requested'
    | 'generated'
    | 'failed'
    | 'manual'
}
export type ConversationSummary = {
  id: number
  title: string
  revision: number
  create_time: number
  update_time: number
  /** Size of the stored document in bytes; 0 when the server has not recorded it. */
  content_bytes?: number
  /**
   * When the server compressed the document of a conversation unopened for a
   * while; 0 while it is stored uncompressed. Opening it restores it.
   */
  archived_at?: number
  /** 's3' once the server keeps the messages in cloud storage as segments. */
  storage?: 'db' | 's3'
}
export type SavedConversation = ConversationSummary & {
  document: ConversationDocument
}
export type ConversationWrite = {
  operation_id: string
  revision: number
  title: string
  document: ConversationDocument
}
/** Every field of a document, so comparisons never miss a new one. */
export const DOCUMENT_KEYS = [
  'messages',
  'config',
  'parameterEnabled',
  'draft',
  'compressionSettings',
  'contextLimits',
  'compression',
  'compressionAttempt',
  'titleGeneration',
] as const satisfies readonly (keyof ConversationDocument)[]
export type PatchableDocumentKey = Exclude<
  keyof ConversationDocument,
  'messages'
>
/**
 * A change to the title, to document fields, or to the tail of the messages.
 * A `null` field removes it. `messages` keeps the first `keep` saved messages
 * and replaces the rest with `append`, so a turn uploads only what it added;
 * the revision guarantees the server holds the same saved prefix.
 */
export type ConversationPatch = {
  operation_id: string
  revision: number
  title?: string
  patch: Partial<
    Record<
      PatchableDocumentKey,
      ConversationDocument[PatchableDocumentKey] | null
    >
  >
  messages?: { keep: number; append: Message[] }
}
export function isConversationPatch(
  write: ConversationWrite | ConversationPatch
): write is ConversationPatch {
  return 'patch' in write
}
export function changedDocumentKeys(
  before: ConversationDocument,
  after: ConversationDocument
): (keyof ConversationDocument)[] {
  return DOCUMENT_KEYS.filter((key) => before[key] !== after[key])
}
export function applyConversationPatch(
  document: ConversationDocument,
  patch: Pick<ConversationPatch, 'patch' | 'messages'>
): ConversationDocument {
  const merged: Record<string, unknown> = { ...document }
  for (const [key, value] of Object.entries(patch.patch)) {
    if (value === null) delete merged[key]
    else merged[key] = value
  }
  if (patch.messages) {
    merged.messages = [
      ...document.messages.slice(0, patch.messages.keep),
      ...patch.messages.append,
    ]
  }
  return merged as unknown as ConversationDocument
}
/** The server lists this many conversations per page. */
export const CONVERSATION_PAGE_SIZE = 30
export type LegacySource = {
  messages: string | null
  config: string | null
  parameter_enabled: string | null
}
export type ImportResult = { conversation_id: number; deleted: boolean }
export type ImportProgress = {
  uploaded: number
  total: number
  phase: 'uploading' | 'verifying' | 'complete'
}
export const conversationSearchSchema = z.object({
  conversation: z.coerce.number().int().positive().optional().catch(undefined),
})
type Envelope<T> = { success: boolean; data: T; message?: string }
const path = '/api/playground/conversations'

export function emptyConversationDocument(
  config = DEFAULT_CONFIG,
  parameterEnabled = DEFAULT_PARAMETER_ENABLED
): ConversationDocument {
  return {
    messages: [],
    config: { ...config },
    parameterEnabled: { ...parameterEnabled },
    draft: '',
    titleGeneration: 'awaiting_reply',
  }
}

export function parseConversation(row: SavedConversation): SavedConversation {
  let titleGeneration: ConversationDocument['titleGeneration'] = 'manual'
  if (row.title === IMPORTED_CONVERSATION_TITLE) titleGeneration = 'ready'
  else if (!row.title) titleGeneration = 'awaiting_reply'
  return {
    ...row,
    document: {
      messages: messagesSchema.parse(row.document.messages),
      config: {
        ...DEFAULT_CONFIG,
        ...playgroundConfigSchema.parse(row.document.config),
      },
      parameterEnabled: {
        ...DEFAULT_PARAMETER_ENABLED,
        ...parameterEnabledSchema.parse(row.document.parameterEnabled),
      },
      draft: z.string().parse(row.document.draft),
      compressionSettings: compressionSettingsSchema
        .optional()
        .parse(row.document.compressionSettings),
      contextLimits: z
        .record(z.string(), z.number().int().positive())
        .optional()
        .parse(row.document.contextLimits),
      compression: compressionSchema.optional().parse(row.document.compression),
      compressionAttempt: z
        .enum(['requested', 'failed'])
        .optional()
        .parse(row.document.compressionAttempt),
      titleGeneration: z
        .enum([
          'awaiting_reply',
          'ready',
          'requested',
          'generated',
          'failed',
          'manual',
        ])
        .catch(titleGeneration)
        .parse(row.document.titleGeneration),
    },
  }
}
export async function listConversations(
  keyword: string,
  page: number,
  signal?: AbortSignal
) {
  const res = await api.get<
    Envelope<{ items: ConversationSummary[]; total: number }>
  >(path, {
    params: { keyword, p: page, page_size: CONVERSATION_PAGE_SIZE },
    signal,
  })
  return requireServerSuccess(res.data).data
}
/** Reads of a segment list that changes while the conversation opens. */
const SEGMENT_LIST_ATTEMPTS = 3
/**
 * Fetches a conversation of the owner; onProgress receives the bytes of the
 * response read so far.
 */
export async function getConversation(
  id: number,
  owner: number,
  signal?: AbortSignal,
  onProgress?: (loaded: number) => void
) {
  const config = {
    signal,
    // The response is gzip-encoded without a length, so XMLHttpRequest
    // cannot tell how far it is. The fetch adapter counts the decoded bytes
    // as they arrive, which the document size in the list puts in proportion.
    // Where fetch cannot stream, XMLHttpRequest still loads the conversation.
    ...(onProgress && {
      adapter: ['fetch', 'xhr'] as ('fetch' | 'xhr')[],
      onDownloadProgress: (event: AxiosProgressEvent) =>
        onProgress(event.loaded),
    }),
  }
  // A conversation kept in cloud storage comes as its segment list, which
  // the browser downloads itself; any other comes whole. A save between
  // reading the list and signing it replaces segments, so the list is read
  // again a few times before the server reads the segments instead.
  for (
    let attempt = 1;
    segmentsSupported() && attempt <= SEGMENT_LIST_ATTEMPTS;
    attempt++
  ) {
    const res = await api.get<
      Envelope<SavedConversation & { segments?: ConversationSegment[] }>
    >(`${path}/${id}`, { ...config, params: { segments: 1 } })
    const row = requireServerSuccess(res.data).data
    if (!row.segments) return parseConversation(row)
    try {
      const messages = await loadSegmentMessages(
        id,
        owner,
        row.segments,
        signal,
        onProgress
      )
      const { segments: _segments, ...rest } = row
      return parseConversation({
        ...rest,
        document: { ...row.document, messages: messages as Message[] },
      })
    } catch (error) {
      if (signal?.aborted) throw error
      if (isSegmentListChanged(error)) continue
      if (!shouldSaveThroughServer(error)) throw error
      break
    }
  }
  const res = await api.get<Envelope<SavedConversation>>(
    `${path}/${id}`,
    config
  )
  return parseConversation(requireServerSuccess(res.data).data)
}
/** The server's own wording for a document over its 8MB limit. */
export const CONVERSATION_SIZE_LIMIT_MESSAGE =
  'Conversation exceeds the size limit'

// The body is measured without encoding a second copy of it.
function serializeWithinLimit(value: unknown): string {
  const body = JSON.stringify(value)
  if (new Blob([body]).size > CONVERSATION_SIZE_LIMIT_BYTES) {
    throw new Error(CONVERSATION_SIZE_LIMIT_MESSAGE)
  }
  return body
}

// The caller keeps the document it sent, so only the saved metadata comes
// back instead of a second copy of the whole conversation.
function savedConfig(signal?: AbortSignal) {
  return {
    signal,
    params: { return: 'meta' },
    headers: { 'Content-Type': 'application/json' },
  }
}

function summaryOf(saved: ConversationSummary): ConversationSummary {
  return {
    id: saved.id,
    title: saved.title,
    revision: saved.revision,
    create_time: saved.create_time,
    update_time: saved.update_time,
    storage: saved.storage,
  }
}

export async function writeConversation(
  id: number | null,
  write: ConversationWrite,
  signal?: AbortSignal
) {
  const body = serializeWithinLimit(write)
  const config = savedConfig(signal)
  const res =
    id === null
      ? await api.post<Envelope<ConversationSummary>>(path, body, config)
      : await api.put<Envelope<ConversationSummary>>(
          `${path}/${id}`,
          body,
          config
        )
  return summaryOf(requireServerSuccess(res.data).data)
}
/**
 * Saves a whole conversation the server keeps in cloud storage: the browser
 * uploads the segments that changed and the server records the list. When
 * the bucket cannot be used, the server stores the whole document itself.
 */
export async function writeConversationSegments(
  id: number,
  owner: number,
  write: ConversationWrite,
  signal?: AbortSignal
) {
  serializeWithinLimit(write)
  let segments: ConversationSegment[]
  try {
    segments = await uploadSegmentMessages(
      id,
      owner,
      write.document.messages,
      signal
    )
    const res = await api.put<Envelope<ConversationSummary>>(
      `${path}/${id}`,
      JSON.stringify({
        ...write,
        document: { ...write.document, messages: [] },
        segments,
      }),
      savedConfig(signal)
    )
    return summaryOf(requireServerSuccess(res.data).data)
  } catch (error) {
    if (signal?.aborted || !shouldSaveThroughServer(error)) throw error
  }
  return writeConversation(id, write, signal)
}
export async function patchConversation(
  id: number,
  patch: ConversationPatch,
  signal?: AbortSignal
) {
  const res = await api.patch<Envelope<ConversationSummary>>(
    `${path}/${id}`,
    serializeWithinLimit(patch),
    savedConfig(signal)
  )
  return summaryOf(requireServerSuccess(res.data).data)
}
export async function deleteConversation(id: number, signal?: AbortSignal) {
  const res = await api.delete<Envelope<null>>(`${path}/${id}`, { signal })
  requireServerSuccess(res.data)
}
// Whether an import failure is final for the bytes on this device: the server
// read them in full and rejected them, so retrying can only fail the same way.
export function isUnrecoverableImportError(error: unknown): boolean {
  if (
    error instanceof Error &&
    error.message === CONVERSATION_SIZE_LIMIT_MESSAGE
  ) {
    return true
  }
  const status = isAxiosError(error) ? error.response?.status : undefined
  return status === 400 || status === 413
}
export async function importConversation(
  source: LegacySource,
  signal?: AbortSignal,
  onProgress?: (progress: ImportProgress) => void
) {
  const bytes = new TextEncoder().encode(JSON.stringify(source))
  if (bytes.length > CONVERSATION_SIZE_LIMIT_BYTES) {
    throw new Error(CONVERSATION_SIZE_LIMIT_MESSAGE)
  }
  const controller = new AbortController()
  const uploadSignal = signal
    ? AbortSignal.any([signal, controller.signal])
    : controller.signal
  const fingerprint = await playgroundUploadHash(bytes)
  const uploadPath = `${path}/import/chunks/${fingerprint}`
  const chunkSize = 256 * 1024
  let uploaded = 0
  onProgress?.({ uploaded, total: bytes.length, phase: 'uploading' })
  try {
    const statusResponse = await retryPlaygroundUpload(
      () =>
        api.get<
          Envelope<{
            chunks: Record<string, string>
            result?: ImportResult
          }>
        >(uploadPath, {
          params: { size: bytes.length },
          signal: uploadSignal,
          disableDuplicate: true,
          skipErrorHandler: true,
        }),
      uploadSignal
    )
    const status = requireServerSuccess(statusResponse.data).data
    if (status.result) {
      onProgress?.({
        uploaded: bytes.length,
        total: bytes.length,
        phase: 'complete',
      })
      return status.result
    }
    let nextIndex = 0
    const count = Math.ceil(bytes.length / chunkSize)
    await Promise.all(
      Array.from({ length: Math.min(3, count) }, async () => {
        while (nextIndex < count) {
          uploadSignal.throwIfAborted()
          const index = nextIndex++
          const chunk = bytes.slice(index * chunkSize, (index + 1) * chunkSize)
          const hash = await playgroundUploadHash(chunk)
          if (status.chunks[String(index)] !== hash) {
            const content = btoa(
              Array.from(chunk, (byte) => String.fromCharCode(byte)).join('')
            )
            const response = await retryPlaygroundUpload(
              () =>
                api.put<Envelope<null>>(
                  uploadPath,
                  { size: bytes.length, index, hash, content },
                  { signal: uploadSignal, skipErrorHandler: true }
                ),
              uploadSignal
            )
            requireServerSuccess(response.data)
          }
          uploaded += chunk.length
          onProgress?.({ uploaded, total: bytes.length, phase: 'uploading' })
        }
      })
    )
    onProgress?.({ uploaded, total: bytes.length, phase: 'verifying' })
    const response = await retryPlaygroundUpload(
      () =>
        api.post<Envelope<ImportResult>>(
          `${uploadPath}/complete`,
          { size: bytes.length },
          { signal: uploadSignal, skipErrorHandler: true }
        ),
      uploadSignal
    )
    const result = requireServerSuccess(response.data).data
    onProgress?.({ uploaded, total: bytes.length, phase: 'complete' })
    return result
  } finally {
    controller.abort()
  }
}

async function playgroundUploadHash(bytes: Uint8Array<ArrayBuffer>) {
  if (!crypto.subtle) {
    const { default: forge } = await import('node-forge')
    const digest = forge.md.sha256.create()
    digest.update(
      Array.from(bytes, (byte) => String.fromCharCode(byte)).join(''),
      'raw'
    )
    return digest.digest().toHex()
  }
  const digest = await crypto.subtle.digest('SHA-256', bytes)
  return Array.from(new Uint8Array(digest), (byte) =>
    byte.toString(16).padStart(2, '0')
  ).join('')
}

async function retryPlaygroundUpload<T>(
  request: () => Promise<T>,
  signal: AbortSignal
): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    signal.throwIfAborted()
    try {
      return await request()
    } catch (error) {
      const status = isAxiosError(error) ? error.response?.status : undefined
      if (
        signal.aborted ||
        attempt >= 3 ||
        (status !== undefined && status !== 429 && status < 500)
      ) {
        throw error
      }
      await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(
          () => {
            signal.removeEventListener('abort', abort)
            resolve()
          },
          300 * 2 ** attempt
        )
        function abort() {
          clearTimeout(timer)
          reject(signal.reason)
        }
        signal.addEventListener('abort', abort, { once: true })
      })
    }
  }
}
