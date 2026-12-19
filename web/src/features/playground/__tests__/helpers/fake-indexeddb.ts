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
 * An in-memory IndexedDB with the parts the playground caches use: versioned
 * opening with upgrades, object stores with array key paths, get, put,
 * delete, clear, count and a cursor over an index. Requests answer
 * asynchronously and a transaction completes once its requests have.
 */
type Row = Record<string, unknown>
type KeyPath = string | string[]

class FakeStoreData {
  rows = new Map<string, Row>()
  indexes = new Map<string, string>()
  constructor(readonly keyPath: KeyPath) {}
  keyOf(value: Row): string {
    const key = Array.isArray(this.keyPath)
      ? this.keyPath.map((part) => value[part])
      : value[this.keyPath]
    return JSON.stringify(key)
  }
}

class FakeDatabaseData {
  version = 0
  stores = new Map<string, FakeStoreData>()
}

class FakeRequest<T = unknown> extends EventTarget {
  result = undefined as T
  error: DOMException | null = null
}

class FakeTransaction extends EventTarget {
  error: DOMException | null = null
  private pending = 0
  private done = false
  constructor(private readonly data: FakeDatabaseData) {
    super()
    this.settleLater()
  }
  objectStore(name: string) {
    const store = this.data.stores.get(name)
    if (!store) throw new DOMException(name, 'NotFoundError')
    return new FakeObjectStore(this, store)
  }
  run<T>(request: FakeRequest<T>, answer: () => T) {
    this.pending++
    queueMicrotask(() => {
      request.result = answer()
      request.dispatchEvent(new Event('success'))
      this.pending--
      this.settleLater()
    })
    return request
  }
  private settleLater() {
    setTimeout(() => {
      if (this.done || this.pending) return
      this.done = true
      this.dispatchEvent(new Event('complete'))
    })
  }
}

class FakeObjectStore {
  constructor(
    private readonly transaction: FakeTransaction,
    private readonly data: FakeStoreData
  ) {}
  get(key: unknown) {
    return this.transaction.run(new FakeRequest(), () =>
      this.data.rows.get(JSON.stringify(key))
    )
  }
  put(value: Row) {
    const copy = structuredClone(value)
    return this.transaction.run(new FakeRequest(), () => {
      this.data.rows.set(this.data.keyOf(copy), copy)
    })
  }
  delete(key: unknown) {
    return this.transaction.run(new FakeRequest(), () => {
      this.data.rows.delete(JSON.stringify(key))
    })
  }
  clear() {
    return this.transaction.run(new FakeRequest(), () => this.data.rows.clear())
  }
  count() {
    return this.transaction.run(new FakeRequest(), () => this.data.rows.size)
  }
  createIndex(name: string, keyPath: string) {
    this.data.indexes.set(name, keyPath)
  }
  index(name: string) {
    const field = this.data.indexes.get(name)
    if (!field) throw new DOMException(name, 'NotFoundError')
    return {
      openCursor: () => {
        const order = [...this.data.rows.entries()].sort(
          ([, a], [, b]) => Number(a[field]) - Number(b[field])
        )
        const request = new FakeRequest<unknown>()
        let position = 0
        const step = () =>
          this.transaction.run(request, () => {
            const entry = order[position]
            if (!entry) return null
            return {
              value: entry[1],
              delete: () => this.data.rows.delete(entry[0]),
              continue: () => {
                position++
                step()
              },
            }
          })
        return step()
      },
    }
  }
}

class FakeConnection extends EventTarget {
  constructor(private readonly data: FakeDatabaseData) {
    super()
  }
  get objectStoreNames() {
    return { contains: (name: string) => this.data.stores.has(name) }
  }
  createObjectStore(name: string, options: { keyPath: KeyPath }) {
    const store = new FakeStoreData(options.keyPath)
    this.data.stores.set(name, store)
    return new FakeObjectStore(new FakeTransaction(this.data), store)
  }
  deleteObjectStore(name: string) {
    this.data.stores.delete(name)
  }
  transaction(_name: string, _mode?: IDBTransactionMode) {
    return new FakeTransaction(this.data)
  }
  close() {}
}

type StoredRows = Record<string, Row[]>

/** Databases by name, as a fake IndexedDB keeps them between openings. */
export class FakeIndexedDB {
  private databases = new Map<string, FakeDatabaseData>()

  /** Creates a database at version as an earlier release left it. */
  seed(
    name: string,
    version: number,
    stores: Record<string, { keyPath: KeyPath; rows: Row[] }>
  ) {
    const data = new FakeDatabaseData()
    data.version = version
    for (const [store, content] of Object.entries(stores)) {
      const created = new FakeStoreData(content.keyPath)
      for (const row of content.rows) created.rows.set(created.keyOf(row), row)
      data.stores.set(store, created)
    }
    this.databases.set(name, data)
  }

  /** The rows of each store of a database, for asserting what it keeps. */
  rows(name: string): StoredRows {
    const data = this.databases.get(name)
    if (!data) return {}
    return Object.fromEntries(
      [...data.stores].map(([store, content]) => [
        store,
        [...content.rows.values()],
      ])
    )
  }

  open(name: string, version: number) {
    const request = new FakeRequest<FakeConnection>()
    queueMicrotask(() => {
      let data = this.databases.get(name)
      if (!data) {
        data = new FakeDatabaseData()
        this.databases.set(name, data)
      }
      if (version < data.version) {
        request.error = new DOMException(name, 'VersionError')
        request.dispatchEvent(new Event('error'))
        return
      }
      request.result = new FakeConnection(data)
      if (version > data.version) {
        const oldVersion = data.version
        data.version = version
        request.dispatchEvent(
          Object.assign(new Event('upgradeneeded'), {
            oldVersion,
            newVersion: version,
          })
        )
      }
      request.dispatchEvent(new Event('success'))
    })
    return request
  }
}
