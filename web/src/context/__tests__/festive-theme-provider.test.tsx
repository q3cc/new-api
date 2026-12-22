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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { FestiveLayer } from '@/components/festive'
import {
  FestiveThemeProvider,
  useFestiveTheme,
} from '@/context/festive-theme-provider'
import { ThemeCustomizationProvider } from '@/context/theme-customization-provider'
import type { FestivePeriod } from '@/lib/festive-theme'
import { STATUS_QUERY_KEY } from '@/lib/status-query'

const seconds = (date: Date) => Math.floor(date.getTime() / 1000)

const CHRISTMAS: FestivePeriod = {
  theme: 'christmas',
  start_time: seconds(new Date(2026, 11, 24)),
  end_time: seconds(new Date(2026, 11, 30, 23, 59, 59)),
}
const NEW_YEAR: FestivePeriod = {
  theme: 'new_year',
  start_time: seconds(new Date(2026, 11, 31)),
  end_time: seconds(new Date(2027, 0, 3, 23, 59, 59)),
}

function Probe() {
  const festive = useFestiveTheme()
  return (
    <>
      <output aria-label='theme'>{festive.theme ?? 'none'}</output>
      <output aria-label='year'>{festive.newYear ?? 'none'}</output>
      <output aria-label='available'>{String(festive.available)}</output>
      <button type='button' onClick={() => festive.setEnabled(false)}>
        Turn off
      </button>
      <button type='button' onClick={() => festive.setEnabled(true)}>
        Turn on
      </button>
      <button
        type='button'
        onClick={() =>
          festive.startPreview({ period: NEW_YEAR, effects: true })
        }
      >
        Preview New Year
      </button>
    </>
  )
}

async function renderAt(now: Date, festiveTheme?: unknown) {
  vi.setSystemTime(now)
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: Infinity, gcTime: Infinity },
    },
  })
  client.setQueryData(STATUS_QUERY_KEY, { festive_theme: festiveTheme })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <FestiveThemeProvider>
          <ThemeCustomizationProvider>
            <Probe />
            <FestiveLayer />
          </ThemeCustomizationProvider>
        </FestiveThemeProvider>
      ),
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await act(() => router.load())
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

const shownTheme = () => screen.getByLabelText('theme').textContent
const appliedPreset = () => document.body.getAttribute('data-theme-preset')
const decorations = () => document.querySelector('.festive-layer')

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ['Date', 'setTimeout', 'clearTimeout'],
    shouldAdvanceTime: true,
  })
  vi.spyOn(window, 'setTimeout')
  localStorage.clear()
  sessionStorage.clear()
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  localStorage.clear()
  sessionStorage.clear()
  document.body.removeAttribute('data-theme-preset')
})

test('an open page follows the periods by itself', async () => {
  await renderAt(new Date(2026, 11, 23, 23, 59, 50), {
    effects: true,
    periods: [CHRISTMAS, NEW_YEAR],
  })
  expect(shownTheme()).toBe('none')
  expect(appliedPreset()).toBeNull()

  await act(() => vi.advanceTimersByTimeAsync(10_000))
  expect(shownTheme()).toBe('christmas')
  expect(appliedPreset()).toBe('festive-christmas')
  expect(screen.getByLabelText('year')).toHaveTextContent('none')

  await act(() => vi.advanceTimersByTimeAsync(7 * 86_400_000))
  expect(shownTheme()).toBe('new_year')
  expect(appliedPreset()).toBe('festive-new-year')
  expect(screen.getByLabelText('year')).toHaveTextContent('2027')

  await act(() => vi.advanceTimersByTimeAsync(4 * 86_400_000))
  expect(shownTheme()).toBe('none')
  expect(appliedPreset()).toBeNull()
  expect(screen.getByLabelText('available')).toHaveTextContent('false')
})

test.each([
  [
    'is shown again',
    () => document.dispatchEvent(new Event('visibilitychange')),
  ],
  ['gets the focus back', () => window.dispatchEvent(new Event('focus'))],
])(
  'a page that slept through a boundary catches up when it %s',
  async (_name, comeBack) => {
    await renderAt(new Date(2026, 11, 23), {
      effects: true,
      periods: [CHRISTMAS],
    })
    vi.setSystemTime(new Date(2026, 11, 25))
    expect(shownTheme()).toBe('none')

    act(() => void comeBack())

    expect(shownTheme()).toBe('christmas')
  }
)

test('a holiday 30 days ahead is waited for in steps a browser timer can hold', async () => {
  await renderAt(new Date(CHRISTMAS.start_time * 1000 - 30 * 86_400_000), {
    effects: true,
    periods: [CHRISTMAS],
  })
  // A longer delay overflows and fires at once, over and over.
  const delays = vi
    .mocked(window.setTimeout)
    .mock.calls.map(([, ms]) => ms ?? 0)
  expect(Math.max(...delays)).toBeGreaterThan(0)
  expect(Math.max(...delays)).toBeLessThanOrEqual(2 ** 31 - 1)

  await act(() => vi.advanceTimersByTimeAsync(30 * 86_400_000 - 5000))
  expect(shownTheme()).toBe('none')
  await act(() => vi.advanceTimersByTimeAsync(5000))
  expect(shownTheme()).toBe('christmas')
})

test('a status without the field changes nothing', async () => {
  await renderAt(new Date(2026, 11, 25))

  expect(shownTheme()).toBe('none')
  expect(appliedPreset()).toBeNull()
  expect(screen.getByLabelText('available')).toHaveTextContent('false')
  expect(decorations()).toBeNull()
})

test('decorations stay out of the way of clicks and screen readers', async () => {
  await renderAt(new Date(2026, 11, 25), {
    effects: true,
    periods: [CHRISTMAS],
  })

  await vi.waitFor(() => expect(decorations()).not.toBeNull())
  expect(decorations()).toHaveAttribute('aria-hidden', 'true')
  // The test browser asks for reduced motion, so nothing may move.
  expect(decorations()).toHaveAttribute('data-still', 'true')
  expect(decorations()?.querySelector('canvas')).toBeNull()
})

test('turning decorations off is remembered, and turning them on forgets it', async () => {
  const status = { effects: true, periods: [CHRISTMAS] }
  const first = await renderAt(new Date(2026, 11, 25), status)

  fireEvent.click(screen.getByRole('button', { name: 'Turn off' }))
  expect(shownTheme()).toBe('none')
  expect(appliedPreset()).toBeNull()
  expect(decorations()).toBeNull()
  expect(screen.getByLabelText('available')).toHaveTextContent('true')
  first.unmount()

  await renderAt(new Date(2026, 11, 25), status)
  expect(shownTheme()).toBe('none')

  fireEvent.click(screen.getByRole('button', { name: 'Turn on' }))
  expect(shownTheme()).toBe('christmas')
  expect(localStorage.getItem('newapi:theme:v1:festive')).toBeNull()
})

test('a chosen color preset keeps its colors and still gets decorations', async () => {
  localStorage.setItem('newapi:theme:v1:preset', 'ocean-breeze')

  await renderAt(new Date(2026, 11, 25), {
    effects: true,
    periods: [CHRISTMAS],
  })

  expect(appliedPreset()).toBe('ocean-breeze')
  await vi.waitFor(() => expect(decorations()).not.toBeNull())
})

test('a preview shows outside the period and leaves with its button', async () => {
  await renderAt(new Date(2026, 5, 1))

  fireEvent.click(screen.getByRole('button', { name: 'Preview New Year' }))
  expect(shownTheme()).toBe('new_year')
  expect(screen.getByLabelText('year')).toHaveTextContent('2027')

  fireEvent.click(screen.getByRole('button', { name: 'Exit preview' }))
  expect(shownTheme()).toBe('none')
  expect(sessionStorage).toHaveLength(0)
})
