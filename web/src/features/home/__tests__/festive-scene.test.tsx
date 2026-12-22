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
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { FestiveLayer } from '@/components/festive'
import { FestiveThemeProvider } from '@/context/festive-theme-provider'
import { api } from '@/lib/api'
import { STATUS_QUERY_KEY } from '@/lib/status-query'

import { Home } from '..'

const NOW = Math.floor(Date.now() / 1000)
const CHRISTMAS = {
  theme: 'christmas',
  start_time: NOW - 60,
  end_time: NOW + 3600,
}

async function renderHome(customContent: string) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: customContent },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(STATUS_QUERY_KEY, {
    festive_theme: { effects: true, periods: [CHRISTMAS] },
  })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <FestiveThemeProvider>
          <Home />
          <FestiveLayer />
        </FestiveThemeProvider>
      ),
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await act(() => router.load())
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

const decorations = () => document.querySelector('.festive-layer')

beforeEach(() => {
  localStorage.clear()
})

afterEach(() => {
  cleanup()
  localStorage.clear()
})

test('the built-in home page gets the full holiday scene', async () => {
  await renderHome('')

  await waitFor(() =>
    expect(decorations()).toHaveAttribute('data-scene', 'home')
  )
  expect(await screen.findByText('Merry Christmas')).toBeInTheDocument()
})

test('a home page with custom content only gets the string lights', async () => {
  await renderHome('Welcome to our gateway')

  expect(await screen.findByText('Welcome to our gateway')).toBeInTheDocument()
  await waitFor(() =>
    expect(decorations()).toHaveAttribute('data-scene', 'quiet')
  )
  expect(screen.queryByText('Merry Christmas')).toBeNull()
})
