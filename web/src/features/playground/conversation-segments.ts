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

import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import {
  readCachedSegments,
  writeCachedSegments,
} from './lib/storage/segment-cache'

/**
 * With cloud storage on, the server keeps the messages of a conversation in a
 * bucket, cut into segments: JSON arrays of whole messages of about
 * SEGMENT_TARGET_BYTES, each stored gzip-compressed under the SHA-256 of the
 * array. The browser downloads and uploads segments itself through signed
 * links, and sends only what changed. The server cuts the same way, so an
 * unchanged run of messages keeps its segment whoever wrote it.
 */
export type ConversationSegment = {
  /** SHA-256 of the uncompressed JSON array; names the segment. */
  hash: string
  generation?: string
  /** SHA-256 and length of the stored gzip bytes. */
  sha256: string
  size: number
  /** Length of the uncompressed JSON array. */
  bytes: number
}
type SignedRequest = {
  method: string
  url: string
  headers?: Record<string, string>
}
type Envelope<T> = { success: boolean; data: T; message?: string }
type SegmentIntent = {
  hash: string
  status: 'exists' | 'upload'
  segment?: ConversationSegment
  upload?: SignedRequest
}

export const SEGMENT_TARGET_BYTES = 256 * 1024
const INTENT_BATCH = 64
const TRANSFER_CONCURRENCY = 4
const path = '/api/playground/conversations'

/**
 * A segment that could not be moved to or from the bucket. The caller then
 * lets the server read or write the whole conversation instead.
 */
export class SegmentTransferError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'SegmentTransferError'
  }
}

/** Whether this browser can hash and compress segments itself. */
export function segmentsSupported(): boolean {
  return (
    typeof crypto !== 'undefined' &&
    Boolean(crypto.subtle) &&
    typeof CompressionStream !== 'undefined' &&
    typeof DecompressionStream !== 'undefined'
  )
}

const encoder = new TextEncoder()

// Segments this page has seen stored for a conversation, so a save does not
// compress again the runs of messages that did not change.
const knownSegments = new Map<string, ConversationSegment>()
const KNOWN_SEGMENT_LIMIT = 2048

function rememberSegment(id: number, segment: ConversationSegment) {
  const key = `${id}:${segment.hash}`
  knownSegments.delete(key)
  knownSegments.set(key, segment)
  if (knownSegments.size > KNOWN_SEGMENT_LIMIT) {
    const oldest = knownSegments.keys().next().value
    if (oldest !== undefined) knownSegments.delete(oldest)
  }
}

/** Cuts messages into JSON arrays the way the server does. */
export function splitMessages(messages: readonly unknown[]): string[] {
  const parts: string[] = []
  let current: string[] = []
  let size = 0
  for (const message of messages) {
    const raw = JSON.stringify(message)
    const length = encoder.encode(raw).length
    if (current.length && size + 1 + length + 1 > SEGMENT_TARGET_BYTES) {
      parts.push(`[${current.join(',')}]`)
      current = []
      size = 0
    }
    // The opening bracket, or the comma before each later message.
    size += 1 + length
    current.push(raw)
  }
  if (current.length) parts.push(`[${current.join(',')}]`)
  return parts
}

async function sha256Hex(bytes: Uint8Array<ArrayBuffer>): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', bytes)
  return Array.from(new Uint8Array(digest), (byte) =>
    byte.toString(16).padStart(2, '0')
  ).join('')
}

async function transform(
  bytes: Uint8Array<ArrayBuffer>,
  stream: CompressionStream | DecompressionStream
): Promise<Uint8Array<ArrayBuffer>> {
  const output = new Blob([bytes]).stream().pipeThrough(stream)
  return new Uint8Array(await new Response(output).arrayBuffer())
}

async function packSegment(raw: Uint8Array<ArrayBuffer>, hash: string) {
  const body = await transform(raw, new CompressionStream('gzip'))
  const segment: ConversationSegment = {
    hash,
    sha256: await sha256Hex(body),
    size: body.length,
    bytes: raw.length,
  }
  return { segment, body }
}

function signedHeaders(signed: SignedRequest): Headers {
  const headers = new Headers()
  for (const [name, value] of Object.entries(signed.headers ?? {})) {
    // The browser sets these itself and refuses a script that tries.
    if (!/^(content-length|host)$/i.test(name)) headers.set(name, value)
  }
  return headers
}

async function transfer(
  signed: SignedRequest,
  signal: AbortSignal | undefined,
  body?: Uint8Array<ArrayBuffer>
): Promise<Response> {
  let response: Response
  try {
    response = await fetch(signed.url, {
      method: signed.method,
      headers: signedHeaders(signed),
      body,
      signal,
      credentials: 'omit',
    })
  } catch (error) {
    if (signal?.aborted) throw error
    throw new SegmentTransferError('Cloud storage cannot be reached')
  }
  if (!response.ok) {
    throw new SegmentTransferError(`Cloud storage answered ${response.status}`)
  }
  return response
}

// Runs tasks a few at a time, stopping at the first failure.
async function eachLimited<T>(
  items: readonly T[],
  task: (item: T) => Promise<void>
): Promise<void> {
  let next = 0
  await Promise.all(
    Array.from(
      { length: Math.min(TRANSFER_CONCURRENCY, items.length) },
      async () => {
        while (next < items.length) await task(items[next++])
      }
    )
  )
}

function isGzip(bytes: Uint8Array): boolean {
  return bytes.length >= 2 && bytes[0] === 0x1f && bytes[1] === 0x8b
}

/**
 * Downloads the messages a conversation's segments hold, taking segments
 * this device has kept from earlier for the owner and verifying each one
 * downloaded.
 * onProgress receives the uncompressed bytes loaded so far.
 */
export async function loadSegmentMessages(
  id: number,
  owner: number,
  segments: readonly ConversationSegment[],
  signal?: AbortSignal,
  onProgress?: (loaded: number) => void
): Promise<unknown[]> {
  for (const segment of segments) rememberSegment(id, segment)
  const texts = await readCachedSegments(
    owner,
    segments.map((item) => item.hash)
  )
  let loaded = 0
  for (const segment of segments) {
    if (texts.has(segment.hash)) loaded += segment.bytes
  }
  onProgress?.(loaded)
  const missing = segments.filter((segment) => !texts.has(segment.hash))
  if (missing.length) {
    const res = await api.post<
      Envelope<{ downloads: Record<string, SignedRequest> }>
    >(
      `${path}/${id}/segments/sign`,
      { hashes: missing.map((segment) => segment.hash) },
      { signal }
    )
    const downloads = requireServerSuccess(res.data).data.downloads
    const fetched = new Map<string, string>()
    await eachLimited(missing, async (segment) => {
      const signed = downloads[segment.hash]
      if (!signed) throw new SegmentTransferError('A segment was not signed')
      const response = await transfer(signed, signal)
      let bytes = new Uint8Array(await response.arrayBuffer())
      // The browser undoes the stored gzip encoding itself unless the
      // bucket does not label it.
      if (isGzip(bytes)) {
        bytes = await transform(bytes, new DecompressionStream('gzip'))
      }
      if ((await sha256Hex(bytes)) !== segment.hash) {
        throw new SegmentTransferError('A downloaded segment is damaged')
      }
      const text = new TextDecoder().decode(bytes)
      texts.set(segment.hash, text)
      fetched.set(segment.hash, text)
      loaded += segment.bytes
      onProgress?.(loaded)
    })
    // The device copy only saves a later download; failing to keep it is
    // not a failure to open. A load cancelled by signing out keeps nothing.
    if (!signal?.aborted) {
      await writeCachedSegments(owner, fetched).catch(() => {})
    }
  }
  const messages: unknown[] = []
  for (const segment of segments) {
    const parsed: unknown = JSON.parse(texts.get(segment.hash) ?? '')
    if (!Array.isArray(parsed)) {
      throw new SegmentTransferError('A segment is not a message list')
    }
    messages.push(...parsed)
  }
  return messages
}

/**
 * Cuts messages into segments, uploads the ones the conversation does not
 * list yet, and returns the list to commit.
 */
export async function uploadSegmentMessages(
  id: number,
  owner: number,
  messages: readonly unknown[],
  signal?: AbortSignal
): Promise<ConversationSegment[]> {
  const parts = await Promise.all(
    splitMessages(messages).map(async (text) => {
      const raw = encoder.encode(text)
      return { text, raw, hash: await sha256Hex(raw) }
    })
  )
  const committed = new Map<string, ConversationSegment>()
  const packed = new Map<string, Uint8Array<ArrayBuffer>>()
  const uploads: { hash: string; signed: SignedRequest }[] = []
  for (let start = 0; start < parts.length; start += INTENT_BATCH) {
    const batch = parts.slice(start, start + INTENT_BATCH)
    const described = await Promise.all(
      batch.map(async (part) => {
        const known = knownSegments.get(`${id}:${part.hash}`)
        if (known) return known
        const { segment, body } = await packSegment(part.raw, part.hash)
        packed.set(part.hash, body)
        return segment
      })
    )
    const res = await api.post<Envelope<{ segments: SegmentIntent[] }>>(
      `${path}/${id}/segments/intent`,
      { segments: described },
      { signal }
    )
    const intents = requireServerSuccess(res.data).data.segments
    const byHash = new Map(intents.map((intent) => [intent.hash, intent]))
    for (const segment of described) {
      const intent = byHash.get(segment.hash)
      if (intent?.status === 'exists' && intent.segment) {
        committed.set(segment.hash, intent.segment)
      } else if (intent?.status === 'upload' && intent.upload) {
        if (!packed.has(segment.hash)) {
          // The conversation no longer lists a segment this page saw it
          // list; the server saves the whole document instead.
          throw new SegmentTransferError('A known segment is gone')
        }
        committed.set(segment.hash, intent.segment ?? segment)
        uploads.push({ hash: segment.hash, signed: intent.upload })
      } else {
        throw new SegmentTransferError('A segment was not accepted')
      }
    }
  }
  await eachLimited(uploads, async (upload) => {
    await transfer(upload.signed, signal, packed.get(upload.hash))
  })
  // What this device just wrote it will read back next.
  if (!signal?.aborted) {
    await writeCachedSegments(
      owner,
      new Map(parts.map((part) => [part.hash, part.text]))
    ).catch(() => {})
  }
  const list = parts.map((part) => {
    const segment = committed.get(part.hash)
    if (!segment) throw new SegmentTransferError('A segment was not accepted')
    return segment
  })
  for (const segment of list) rememberSegment(id, segment)
  return list
}

/**
 * Whether signing failed because a save replaced the conversation's segment
 * list after it was read: the server answers 409 without a code then.
 */
export function isSegmentListChanged(error: unknown): boolean {
  if (!isAxiosError(error) || error.response?.status !== 409) return false
  return !(error.response.data as { code?: string } | undefined)?.code
}

/**
 * Whether a failed segment save should be retried as a whole-document save
 * through the server: the bucket could not be used, a segment did not
 * arrive, or the user's daily transfer allowance is spent.
 */
export function shouldSaveThroughServer(error: unknown): boolean {
  if (error instanceof SegmentTransferError) return true
  if (!isAxiosError(error)) return false
  const code = (error.response?.data as { code?: string } | undefined)?.code
  return (
    code === 'SEGMENT_MISSING' ||
    code === 'OBJECT_STORAGE_DISABLED' ||
    code === 'OBJECT_QUOTA_EXCEEDED'
  )
}
