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
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { ConfigDrawer } from '@/components/config-drawer'
import { ProfileDropdown } from '@/components/profile-dropdown'
import { SidebarProvider } from '@/components/ui/sidebar'
import { DirectionProvider } from '@/context/direction-provider'
import {
  FestiveThemeProvider,
  useFestiveTheme,
} from '@/context/festive-theme-provider'
import { LayoutProvider } from '@/context/layout-provider'
import { AuthLayout } from '@/features/auth/auth-layout'
import { STATUS_QUERY_KEY } from '@/lib/status-query'

import { FestiveToggle } from '../festive-toggle'

const STORAGE_KEY = 'newapi:theme:v1:festive'
const NOW = Math.floor(Date.now() / 1000)
const RUNNING = {
  theme: 'christmas',
  start_time: NOW - 60,
  end_time: NOW + 3600,
}
const AHEAD = {
  theme: 'christmas',
  start_time: NOW + 3600,
  end_time: NOW + 7200,
}

function ShownTheme() {
  return <output>{useFestiveTheme().theme ?? 'none'}</output>
}

async function renderDuring(period: typeof RUNNING, ui: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(STATUS_QUERY_KEY, {
    festive_theme: { effects: true, periods: [period] },
  })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <FestiveThemeProvider>
          <ShownTheme />
          {ui}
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

const shownTheme = () =>
  screen.getByRole('status', { hidden: true }).textContent
const findToggle = () =>
  screen.queryByRole('button', { name: 'Holiday decorations' })

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.clear()
  sessionStorage.clear()
})

test('the sign-in page lets a visitor turn decorations off and on again', async () => {
  await renderDuring(RUNNING, <AuthLayout>form</AuthLayout>)
  const toggle = screen.getByRole('button', { name: 'Holiday decorations' })
  expect(toggle).toHaveAttribute('aria-pressed', 'true')

  fireEvent.click(toggle)
  expect(shownTheme()).toBe('none')
  expect(localStorage.getItem(STORAGE_KEY)).toBe('off')
  expect(toggle).toHaveAttribute('aria-pressed', 'false')

  fireEvent.click(toggle)
  expect(shownTheme()).toBe('christmas')
  expect(localStorage.getItem(STORAGE_KEY)).toBeNull()
})

test('the toggle is hidden before the holiday starts', async () => {
  await renderDuring(AHEAD, <FestiveToggle />)

  expect(findToggle()).toBeNull()
})

test('the toggle is hidden during a preview, which ignores it', async () => {
  sessionStorage.setItem(
    'newapi:festive-preview:v1',
    JSON.stringify({ period: { ...RUNNING, theme: 'new_year' }, effects: true })
  )

  await renderDuring(RUNNING, <FestiveToggle />)

  expect(shownTheme()).toBe('new_year')
  expect(findToggle()).toBeNull()
})

test('the avatar menu turns decorations off', async () => {
  await renderDuring(RUNNING, <ProfileDropdown />)
  fireEvent.click(screen.getByRole('button'))

  const item = await screen.findByRole('menuitemcheckbox', {
    name: 'Holiday decorations',
  })
  expect(item).toHaveAttribute('aria-checked', 'true')
  fireEvent.click(item)

  expect(shownTheme()).toBe('none')
  expect(localStorage.getItem(STORAGE_KEY)).toBe('off')
})

test('the avatar menu has no switch outside a holiday', async () => {
  await renderDuring(AHEAD, <ProfileDropdown />)
  fireEvent.click(screen.getByRole('button'))

  await screen.findByRole('menuitem', { name: 'Sign out' })
  expect(screen.queryByRole('menuitemcheckbox')).toBeNull()
})

test('resetting the theme settings turns decorations back on', async () => {
  localStorage.setItem(STORAGE_KEY, 'off')
  await renderDuring(
    RUNNING,
    <DirectionProvider>
      <LayoutProvider>
        <SidebarProvider>
          <ConfigDrawer />
        </SidebarProvider>
      </LayoutProvider>
    </DirectionProvider>
  )
  expect(shownTheme()).toBe('none')
  fireEvent.click(screen.getByRole('button', { name: 'Open theme settings' }))

  fireEvent.click(await screen.findByRole('button', { name: /^Reset all/ }))

  expect(shownTheme()).toBe('christmas')
  expect(localStorage.getItem(STORAGE_KEY)).toBeNull()
})
