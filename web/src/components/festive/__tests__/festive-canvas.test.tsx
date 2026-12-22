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
import { act, cleanup, render } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { FestiveCanvas } from '../festive-canvas'

/** Frames the browser still owes the page; none may be left while it rests. */
let pendingFrames: Set<number>
let reportOnScreen: (isIntersecting: boolean) => void

function setTabHidden(hidden: boolean) {
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(hidden)
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
}

beforeEach(() => {
  pendingFrames = new Set()
  let lastFrame = 0
  vi.spyOn(window, 'requestAnimationFrame').mockImplementation(() => {
    lastFrame += 1
    pendingFrames.add(lastFrame)
    return lastFrame
  })
  vi.spyOn(window, 'cancelAnimationFrame').mockImplementation((frame) => {
    pendingFrames.delete(frame)
  })
  // jsdom has no canvas. The snowflake is drawn once up front; frames never are.
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(
    new Proxy({} as CanvasRenderingContext2D, {
      get: () => () => undefined,
      set: () => true,
    })
  )
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      constructor(callback: IntersectionObserverCallback) {
        reportOnScreen = (isIntersecting) =>
          callback(
            [{ isIntersecting } as IntersectionObserverEntry],
            this as unknown as IntersectionObserver
          )
      }
      observe() {}
      disconnect() {}
    }
  )
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

test('stops drawing while the tab is hidden and goes on when it is back', () => {
  render(<FestiveCanvas effect='snow' />)
  expect(pendingFrames.size).toBe(1)

  setTabHidden(true)
  expect(pendingFrames.size).toBe(0)

  setTabHidden(false)
  expect(pendingFrames.size).toBe(1)
})

test('stops drawing while the canvas is scrolled off screen', () => {
  render(<FestiveCanvas effect='fireworks' />)

  reportOnScreen(false)
  expect(pendingFrames.size).toBe(0)

  reportOnScreen(true)
  expect(pendingFrames.size).toBe(1)
})

test('leaves no frame behind when it is removed', () => {
  const view = render(<FestiveCanvas effect='confetti' />)
  expect(pendingFrames.size).toBe(1)

  view.unmount()

  expect(pendingFrames.size).toBe(0)
})
