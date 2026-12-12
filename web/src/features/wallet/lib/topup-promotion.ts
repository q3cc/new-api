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
import type { TopUpPromotionTier } from '../types'

export type TopUpPromotionStanding = {
  /** Share of the bar filled, 0–100, with the tiers spaced evenly along it */
  percent: number
  /** The next tier to reach, or null once the top tier is reached */
  next: TopUpPromotionTier | null
  /** Top-up still needed to reach the next tier */
  remaining: number
}

/**
 * Where a cumulative top-up stands among promotion tiers sorted by amount.
 * Tiers are spaced evenly, so the small first tiers stay visible beside the
 * large last one.
 */
export function getTopUpPromotionStanding(
  tiers: TopUpPromotionTier[],
  paid: number
): TopUpPromotionStanding {
  for (const [index, tier] of tiers.entries()) {
    if (paid >= tier.amount) continue
    const lower = index === 0 ? 0 : tiers[index - 1].amount
    const fraction = Math.max(paid - lower, 0) / (tier.amount - lower)
    return {
      percent: ((index + fraction) / tiers.length) * 100,
      next: tier,
      remaining: Math.round((tier.amount - paid) * 100) / 100,
    }
  }
  return { percent: 100, next: null, remaining: 0 }
}
