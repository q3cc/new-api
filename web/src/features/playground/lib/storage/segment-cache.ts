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

/**
 * Conversation segments kept on this device, by the user they were read or
 * written for and the SHA-256 that names them, so opening a conversation again
 * downloads only segments that changed. A segment's hash names its content,
 * so a kept copy never goes stale; the least recently used ones go once the
 * cache holds SEGMENT_CACHE_LIMIT. Signing out clears the cache.
 */
type CachedSegment = { owner: number; hash: string; text: string; used: number }

const databaseName = 'new-api-playground-segments'
const storeName = 'segments'
// Version 1 kept segments by hash alone, readable by whoever used the browser
// next; upgrading drops them.
const databaseVersion = 2
export const SEGMENT_CACHE_LIMIT = 300

let database: Promise<IDBDatabase> | undefined

function openDatabase(): Promise<IDBDatabase> {
  if (database) return database
  const opening: Promise<IDBDatabase> = new Promise((resolve, reject) => {
    if (typeof indexedDB === 'undefined') {
      reject(new Error('IndexedDB is unavailable'))
      return
    }
    const request = indexedDB.open(databaseName, databaseVersion)
    request.addEventListener('upgradeneeded', () => {
      const db = request.result
      if (db.objectStoreNames.contains(storeName)) {
        db.deleteObjectStore(storeName)
      }
      const store = db.createObjectStore(storeName, {
        keyPath: ['owner', 'hash'],
      })
      store.createIndex('used', 'used')
    })
    request.addEventListener('success', () => {
      const db = request.result
      const forget = () => {
        if (database === opening) database = undefined
      }
      db.addEventListener('close', forget)
      db.addEventListener('versionchange', () => {
        forget()
        db.close()
      })
      resolve(db)
    })
    request.addEventListener('error', () => {
      if (database === opening) database = undefined
      reject(new Error('Unable to open the segment cache'))
    })
  })
  database = opening
  return opening
}

function finished(transaction: IDBTransaction): Promise<void> {
  return new Promise((resolve, reject) => {
    transaction.addEventListener('complete', () => resolve())
    transaction.addEventListener('error', () => reject(transaction.error))
    transaction.addEventListener('abort', () => reject(transaction.error))
  })
}

/**
 * Returns the segments among hashes kept for owner; an unusable cache has
 * none.
 */
export async function readCachedSegments(
  owner: number,
  hashes: readonly string[]
): Promise<Map<string, string>> {
  const found = new Map<string, string>()
  if (!hashes.length) return found
  let db: IDBDatabase
  try {
    db = await openDatabase()
  } catch {
    return found
  }
  try {
    const transaction = db.transaction(storeName, 'readwrite')
    const store = transaction.objectStore(storeName)
    const now = Date.now()
    for (const hash of new Set(hashes)) {
      const request = store.get([owner, hash])
      request.addEventListener('success', () => {
        const value = request.result as CachedSegment | undefined
        if (!value) return
        found.set(hash, value.text)
        store.put({ ...value, used: now })
      })
    }
    await finished(transaction)
  } catch {
    return new Map()
  }
  return found
}

/**
 * Keeps segments for owner, dropping the least recently used beyond the
 * limit.
 */
export async function writeCachedSegments(
  owner: number,
  segments: ReadonlyMap<string, string>
): Promise<void> {
  if (!segments.size) return
  const db = await openDatabase()
  const transaction = db.transaction(storeName, 'readwrite')
  const store = transaction.objectStore(storeName)
  const now = Date.now()
  for (const [hash, text] of segments) {
    store.put({ owner, hash, text, used: now } satisfies CachedSegment)
  }
  const count = store.count()
  count.addEventListener('success', () => {
    let excess = count.result - SEGMENT_CACHE_LIMIT
    if (excess <= 0) return
    const cursor = store.index('used').openCursor()
    cursor.addEventListener('success', () => {
      const current = cursor.result
      if (!current || excess <= 0) return
      current.delete()
      excess--
      current.continue()
    })
  })
  await finished(transaction)
}

/** Removes every kept segment, as signing out does. */
export async function clearCachedSegments(): Promise<void> {
  const db = await openDatabase()
  const transaction = db.transaction(storeName, 'readwrite')
  transaction.objectStore(storeName).clear()
  await finished(transaction)
}
