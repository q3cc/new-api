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
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { FakeIndexedDB } from './helpers/fake-indexeddb'

const databaseName = 'new-api-playground-segments'
const hash = 'a'.repeat(64)
let fake: FakeIndexedDB

// Each case opens the cache afresh, as a new page would.
const loadCache = () => import('../lib/storage/segment-cache')

beforeEach(() => {
  vi.resetModules()
  fake = new FakeIndexedDB()
  vi.stubGlobal('indexedDB', fake)
})
afterEach(() => vi.unstubAllGlobals())

it('finds a kept segment only for the account it was kept for', async () => {
  const cache = await loadCache()
  await cache.writeCachedSegments(1, new Map([[hash, '[{"key":"m1"}]']]))

  const own = await cache.readCachedSegments(1, [hash])
  const other = await cache.readCachedSegments(2, [hash])

  expect(own.get(hash)).toBe('[{"key":"m1"}]')
  expect(other.size).toBe(0)
})

it('drops segments kept without an account when the cache upgrades', async () => {
  fake.seed(databaseName, 1, {
    segments: {
      keyPath: 'hash',
      rows: [{ hash, text: '[{"key":"m1"}]', used: 1 }],
    },
  })
  const cache = await loadCache()

  const found = await cache.readCachedSegments(1, [hash])

  expect(found.size).toBe(0)
  expect(fake.rows(databaseName).segments).toEqual([])
})

it('removes the segments of every account when the user signs out', async () => {
  const cache = await loadCache()
  await cache.writeCachedSegments(1, new Map([[hash, '[{"key":"m1"}]']]))
  await cache.writeCachedSegments(2, new Map([[hash, '[{"key":"m1"}]']]))
  const { clearAuthentication } = await import('@/lib/auth-session')

  clearAuthentication(false)

  await vi.waitFor(() => expect(fake.rows(databaseName).segments).toEqual([]))
})
