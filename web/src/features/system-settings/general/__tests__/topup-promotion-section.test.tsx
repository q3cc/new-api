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
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { topUpPromotionOptionUpdates } from '../topup-promotion-form'
import { TopUpPromotionSection } from '../topup-promotion-section'

const DOUBLE_12_TIERS = JSON.stringify(
  [10, 50, 100, 200, 400, 500].map((amount) => ({
    amount,
    bonus_percent: 5,
  }))
)

function Fixture(props: { enabled: boolean; startTime: number }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <TopUpPromotionSection
          defaultValues={{
            'topup_promotion_setting.enabled': props.enabled,
            'topup_promotion_setting.name': 'Double 12',
            'topup_promotion_setting.start_time': props.startTime,
            'topup_promotion_setting.end_time': props.startTime
              ? props.startTime + 5 * 86400
              : 0,
            'topup_promotion_setting.tiers': DOUBLE_12_TIERS,
          }}
        />
      </SettingsPageProvider>
    </>
  )
}

async function renderSettings(props: { enabled: boolean; startTime: number }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <Fixture {...props} /> }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return screen.findByRole('switch', { name: 'Enable top-up promotion' })
}

beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

test('the Double 12 tiers summarise topping up 500 as 25 extra', async () => {
  await renderSettings({ enabled: false, startTime: 1797004800 })

  expect(
    screen.getByText('Topping up 500 in all receives 25 extra.')
  ).toBeInTheDocument()
  expect(
    screen.getAllByRole('spinbutton', { name: 'Cumulative top-up' })
  ).toHaveLength(6)
})

test('the duplicate tier error clears once the new tiers get different amounts', async () => {
  await renderSettings({ enabled: false, startTime: 1797004800 })
  const addTier = screen.getByRole('button', { name: 'Add tier' })

  fireEvent.click(addTier)
  fireEvent.click(addTier)
  fireEvent.click(addTier)
  const amounts = screen.getAllByRole('spinbutton', {
    name: 'Cumulative top-up',
  })
  fireEvent.change(amounts[6], { target: { value: '600' } })
  expect(
    await screen.findByText('Each tier needs a different amount')
  ).toBeInTheDocument()

  fireEvent.change(amounts[7], { target: { value: '700' } })
  fireEvent.change(amounts[8], { target: { value: '800' } })

  await waitFor(() =>
    expect(
      screen.queryByText('Each tier needs a different amount')
    ).not.toBeInTheDocument()
  )
})

test('enabling a promotion without a start time shows an error and saves nothing', async () => {
  const toggle = await renderSettings({ enabled: false, startTime: 0 })
  const save = screen.getByRole('button', {
    name: 'Save top-up promotion settings',
  })

  fireEvent.click(toggle)
  await waitFor(() => expect(save).toBeEnabled())
  fireEvent.click(save)

  expect(
    await screen.findByText('Set when the promotion starts')
  ).toBeInTheDocument()
  expect(api.put).not.toHaveBeenCalled()
})

test('saving switches the promotion on after its period and tiers', () => {
  const settings = {
    'topup_promotion_setting.enabled': false,
    'topup_promotion_setting.name': '',
    'topup_promotion_setting.start_time': 0,
    'topup_promotion_setting.end_time': 0,
    'topup_promotion_setting.tiers': '[]',
  }

  const updates = topUpPromotionOptionUpdates(
    {
      enabled: true,
      name: ' Double 12 ',
      start: new Date(1797004800 * 1000),
      end: new Date(1797436800 * 1000),
      tiers: [
        { amount: 50, bonus_percent: 5 },
        { amount: 10, bonus_percent: 5 },
      ],
    },
    settings
  )

  expect(updates).toEqual([
    { key: 'topup_promotion_setting.name', value: 'Double 12' },
    { key: 'topup_promotion_setting.start_time', value: '1797004800' },
    { key: 'topup_promotion_setting.end_time', value: '1797436800' },
    {
      key: 'topup_promotion_setting.tiers',
      value:
        '[{"amount":10,"bonus_percent":5},{"amount":50,"bonus_percent":5}]',
    },
    { key: 'topup_promotion_setting.enabled', value: true },
  ])
})
