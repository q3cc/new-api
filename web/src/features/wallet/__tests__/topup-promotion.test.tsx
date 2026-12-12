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
import { cleanup, render, screen } from '@testing-library/react'
import { createInstance } from 'i18next'
import { I18nextProvider, initReactI18next } from 'react-i18next'
import { afterEach, beforeEach, expect, test } from 'vitest'

import { TopUpPromotionProgressBar } from '../components/topup-promotion-progress'
import type { TopUpPromotionProgress } from '../types'

const i18n = createInstance()

beforeEach(async () => {
  // No resources: keys render as written, with values interpolated.
  await i18n.use(initReactI18next).init({
    lng: 'en',
    resources: {},
    nsSeparator: false,
    keySeparator: false,
    interpolation: { escapeValue: false },
  })
})

afterEach(() => {
  cleanup()
})

function promotion(paid: number, bonus: number): TopUpPromotionProgress {
  return {
    active: true,
    name: 'Double 12',
    start_time: 1797004800,
    end_time: 1797436799,
    tiers: [
      { amount: 10, bonus_percent: 5, bonus: 0.5 },
      { amount: 50, bonus_percent: 5, bonus: 2.5 },
      { amount: 100, bonus_percent: 5, bonus: 5 },
      { amount: 200, bonus_percent: 5, bonus: 10 },
      { amount: 400, bonus_percent: 5, bonus: 20 },
      { amount: 500, bonus_percent: 5, bonus: 25 },
    ],
    paid_amount: paid,
    bonus_amount: bonus,
  }
}

function renderBar(value?: TopUpPromotionProgress, usdExchangeRate = 1) {
  render(
    <I18nextProvider i18n={i18n}>
      <TopUpPromotionProgressBar
        promotion={value}
        usdExchangeRate={usdExchangeRate}
      />
    </I18nextProvider>
  )
}

test('with no running promotion nothing is shown', () => {
  renderBar({ active: false, paid_amount: 0, bonus_amount: 0 })

  expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
})

test('halfway between two tiers the bar fills to that point and names the next tier', () => {
  renderBar(promotion(30, 0.5))

  // Six evenly spaced tiers: one full segment plus half of the second.
  expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '25')
  expect(
    screen.getByText('Topped up 30 in the promotion, bonus received 0.5')
  ).toBeVisible()
  expect(
    screen.getByText('Top up 20 more to reach 50 for a total bonus of 2.5')
  ).toBeVisible()
})

test('past the top tier the bar is full and says every bonus is in', () => {
  renderBar(promotion(600, 25))

  expect(screen.getByRole('progressbar')).toHaveAttribute(
    'aria-valuenow',
    '100'
  )
  expect(
    screen.getByText('Top tier reached, all bonuses received')
  ).toBeVisible()
})

test('amounts are shown in the unit of the preset amounts', () => {
  renderBar(promotion(30, 0.5), 2)

  expect(
    screen.getByText('Top up 40 more to reach 100 for a total bonus of 5')
  ).toBeVisible()
})
