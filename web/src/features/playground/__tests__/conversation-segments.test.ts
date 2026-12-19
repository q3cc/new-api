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
import { Blob as NodeBlob } from 'node:buffer'
import { createHash, webcrypto } from 'node:crypto'
import { CompressionStream, DecompressionStream } from 'node:stream/web'
import { gunzipSync, gzipSync } from 'node:zlib'

import { AxiosError, type AxiosResponse } from 'axios'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import {
  SEGMENT_TARGET_BYTES,
  splitMessages,
  type ConversationSegment,
} from '../conversation-segments'
import {
  getConversation,
  writeConversationSegments,
  type ConversationWrite,
} from '../conversations-api'

const sha = (data: string | Uint8Array) =>
  createHash('sha256').update(data).digest('hex')
const message = (key: string, content: string) => ({
  key,
  from: 'user',
  status: 'complete',
  versions: [{ id: `${key}-v`, content }],
})
const document = (messages: unknown[]) => ({
  messages,
  config: { model: 'gpt-test' },
  parameterEnabled: {},
  draft: '',
})
function stored(messages: unknown[]): {
  segment: ConversationSegment
  body: Buffer
} {
  const raw = `[${messages.map((item) => JSON.stringify(item)).join(',')}]`
  const body = gzipSync(raw)
  return {
    segment: {
      hash: sha(raw),
      sha256: sha(body),
      size: body.length,
      bytes: Buffer.byteLength(raw),
    },
    body,
  }
}
const ok = <T>(data: T) => ({ data: { success: true, data } }) as AxiosResponse
const row = {
  id: 7,
  title: 'Notes',
  revision: 3,
  create_time: 1,
  update_time: 2,
  storage: 's3' as const,
}

beforeEach(() => {
  vi.stubGlobal('crypto', webcrypto)
  vi.stubGlobal('CompressionStream', CompressionStream)
  vi.stubGlobal('DecompressionStream', DecompressionStream)
  vi.stubGlobal('Blob', NodeBlob)
})
afterEach(() => vi.unstubAllGlobals())

it('cuts messages at message boundaries into segments of at most the target size, keeping their order', () => {
  const large = message('big', 'x'.repeat(SEGMENT_TARGET_BYTES))
  const small = Array.from({ length: 40 }, (_, index) =>
    message(`m${index}`, 'y'.repeat(10_000))
  )
  const parts = splitMessages([...small, large, message('last', 'z')])

  const keys = parts.flatMap((part) =>
    (JSON.parse(part) as { key: string }[]).map((item) => item.key)
  )
  expect(keys).toEqual([...small.map((item) => item.key), 'big', 'last'])
  for (const part of parts) {
    const count = (JSON.parse(part) as unknown[]).length
    if (count > 1) {
      expect(Buffer.byteLength(part)).toBeLessThanOrEqual(SEGMENT_TARGET_BYTES)
    }
  }
  expect(parts.find((part) => part.includes('"big"'))).toBe(
    `[${JSON.stringify(large)}]`
  )
})

it('opens a conversation in cloud storage by downloading and verifying its segments', async () => {
  const first = stored([message('m1', 'hello')])
  const second = stored([message('m2', 'world')])
  const get = vi.spyOn(api, 'get').mockResolvedValue(
    ok({
      ...row,
      document: document([]),
      segments: [first.segment, second.segment],
    })
  )
  vi.spyOn(api, 'post').mockResolvedValue(
    ok({
      downloads: {
        [first.segment.hash]: { method: 'GET', url: 'https://bucket/1' },
        [second.segment.hash]: { method: 'GET', url: 'https://bucket/2' },
      },
    })
  )
  const fetch = vi.fn(
    async (url: string, _init?: RequestInit) =>
      new Response(new Uint8Array(url.endsWith('1') ? first.body : second.body))
  )
  vi.stubGlobal('fetch', fetch)

  const opened = await getConversation(7, 1)

  expect(get).toHaveBeenCalledTimes(1)
  expect(get.mock.calls[0][1]?.params).toEqual({ segments: 1 })
  expect(opened.document.messages.map((item) => item.key)).toEqual(['m1', 'm2'])
  expect(fetch.mock.calls[0][1]).toMatchObject({ credentials: 'omit' })
})

it('opens through the server when a downloaded segment does not match its hash', async () => {
  const first = stored([message('m1', 'hello')])
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(
      ok({ ...row, document: document([]), segments: [first.segment] })
    )
    .mockResolvedValueOnce(
      ok({ ...row, document: document([message('m1', 'hello')]) })
    )
  vi.spyOn(api, 'post').mockResolvedValue(
    ok({
      downloads: {
        [first.segment.hash]: { method: 'GET', url: 'https://bucket/1' },
      },
    })
  )
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response(gzipSync('[{"key":"forged"}]')))
  )

  const opened = await getConversation(7, 1)

  expect(get).toHaveBeenCalledTimes(2)
  expect(get.mock.calls[1][1]?.params).toBeUndefined()
  expect(opened.document.messages.map((item) => item.key)).toEqual(['m1'])
})

const listChanged = () =>
  new AxiosError('conflict', '409', undefined, undefined, {
    status: 409,
    data: {
      success: false,
      message:
        'This conversation has changed. Load the latest version or save a copy.',
    },
  } as AxiosResponse)

it('reads the segment list again and opens the new one when a save replaces a segment before signing', async () => {
  const first = stored([message('m1', 'hello')])
  const replaced = stored([message('m2', 'partial')])
  const latest = stored([message('m2', 'partial reply, now complete')])
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(
      ok({
        ...row,
        document: document([]),
        segments: [first.segment, replaced.segment],
      })
    )
    .mockResolvedValueOnce(
      ok({
        ...row,
        revision: 4,
        document: document([]),
        segments: [first.segment, latest.segment],
      })
    )
  const post = vi
    .spyOn(api, 'post')
    .mockRejectedValueOnce(listChanged())
    .mockResolvedValueOnce(
      ok({
        downloads: {
          [first.segment.hash]: { method: 'GET', url: 'https://bucket/1' },
          [latest.segment.hash]: { method: 'GET', url: 'https://bucket/2' },
        },
      })
    )
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async (url: string) =>
        new Response(
          new Uint8Array(url.endsWith('1') ? first.body : latest.body)
        )
    )
  )

  const opened = await getConversation(7, 1)

  expect(get).toHaveBeenCalledTimes(2)
  expect(get.mock.calls.map((call) => call[1]?.params)).toEqual([
    { segments: 1 },
    { segments: 1 },
  ])
  expect(post.mock.calls[1][1]).toEqual({
    hashes: [first.segment.hash, latest.segment.hash],
  })
  expect(opened.revision).toBe(4)
  expect(
    opened.document.messages.map((item) => item.versions[0].content)
  ).toEqual(['hello', 'partial reply, now complete'])
})

it('opens through the server after the segment list changes on three attempts in a row', async () => {
  const first = stored([message('m1', 'hello')])
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(
      ok({ ...row, document: document([]), segments: [first.segment] })
    )
    .mockResolvedValueOnce(
      ok({ ...row, document: document([]), segments: [first.segment] })
    )
    .mockResolvedValueOnce(
      ok({ ...row, document: document([]), segments: [first.segment] })
    )
    .mockResolvedValueOnce(
      ok({ ...row, document: document([message('m1', 'hello')]) })
    )
  const post = vi.spyOn(api, 'post').mockRejectedValue(listChanged())

  const opened = await getConversation(7, 1)

  expect(post).toHaveBeenCalledTimes(3)
  expect(get).toHaveBeenCalledTimes(4)
  expect(get.mock.calls[3][1]?.params).toBeUndefined()
  expect(opened.document.messages.map((item) => item.key)).toEqual(['m1'])
})

it('fails to open without reading the list again when signing is refused for another reason', async () => {
  const first = stored([message('m1', 'hello')])
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue(
      ok({ ...row, document: document([]), segments: [first.segment] })
    )
  const forbidden = new AxiosError('forbidden', '403', undefined, undefined, {
    status: 403,
    data: { success: false, message: 'Forbidden' },
  } as AxiosResponse)
  vi.spyOn(api, 'post').mockRejectedValue(forbidden)

  await expect(getConversation(7, 1)).rejects.toBe(forbidden)
  expect(get).toHaveBeenCalledTimes(1)
})

it('uploads only the segments the conversation does not list and commits the list with empty messages', async () => {
  const kept = stored([message('m1', 'hello')])
  const write: ConversationWrite = {
    operation_id: 'operation-0000001',
    revision: 3,
    title: 'Notes',
    document: document([
      message('m1', 'hello'),
      message('m2', 'x'.repeat(SEGMENT_TARGET_BYTES)),
    ]) as ConversationWrite['document'],
  }
  const tail = stored([write.document.messages[1]])
  const post = vi.spyOn(api, 'post').mockResolvedValue(
    ok({
      segments: [
        { hash: kept.segment.hash, status: 'exists', segment: kept.segment },
        {
          hash: tail.segment.hash,
          status: 'upload',
          segment: { ...tail.segment, generation: 'new-upload' },
          upload: {
            method: 'PUT',
            url: 'https://bucket/tail',
            headers: {
              'x-amz-checksum-sha256': 'signed',
              'content-length': '1',
            },
          },
        },
      ],
    })
  )
  const fetch = vi.fn(async () => new Response(null, { status: 200 }))
  vi.stubGlobal('fetch', fetch)
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue(ok({ ...row, revision: 4 }))

  const saved = await writeConversationSegments(7, 1, write)

  expect(post.mock.calls[0][0]).toBe(
    '/api/playground/conversations/7/segments/intent'
  )
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit]
  expect(url).toBe('https://bucket/tail')
  expect((init.headers as Headers).get('x-amz-checksum-sha256')).toBe('signed')
  expect((init.headers as Headers).has('content-length')).toBe(false)
  expect(gunzipSync(init.body as Uint8Array).toString()).toBe(
    `[${JSON.stringify(write.document.messages[1])}]`
  )
  const body = JSON.parse(put.mock.calls[0][1] as string)
  expect(body.document.messages).toEqual([])
  expect(body.segments[1].generation).toBe('new-upload')
  expect(body.segments.map((item: ConversationSegment) => item.hash)).toEqual([
    kept.segment.hash,
    tail.segment.hash,
  ])
  expect(saved).toMatchObject({ revision: 4, storage: 's3' })
})

it('saves the whole document through the server when a committed segment did not arrive', async () => {
  const write: ConversationWrite = {
    operation_id: 'operation-0000002',
    revision: 3,
    title: 'Notes',
    document: document([
      message('m1', 'hello'),
    ]) as ConversationWrite['document'],
  }
  const segment = stored([write.document.messages[0]]).segment
  vi.spyOn(api, 'post').mockResolvedValue(
    ok({ segments: [{ hash: segment.hash, status: 'exists', segment }] })
  )
  const missing = new AxiosError('conflict', '409', undefined, undefined, {
    status: 409,
    data: { success: false, code: 'SEGMENT_MISSING' },
  } as AxiosResponse)
  const put = vi
    .spyOn(api, 'put')
    .mockRejectedValueOnce(missing)
    .mockResolvedValueOnce(ok({ ...row, revision: 4 }))

  await writeConversationSegments(7, 1, write)

  expect(put).toHaveBeenCalledTimes(2)
  const fallback = JSON.parse(put.mock.calls[1][1] as string)
  expect(fallback.segments).toBeUndefined()
  expect(
    fallback.document.messages.map((item: { key: string }) => item.key)
  ).toEqual(['m1'])
})
