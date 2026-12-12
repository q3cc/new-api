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
import * as z from 'zod'

const tierSchema = z.object({
  amount: z.number().positive('Tier amount must be greater than 0'),
  bonus_percent: z
    .number()
    .positive('Bonus must be between 0 and 100%')
    .max(100, 'Bonus must be between 0 and 100%'),
})

export const topUpPromotionSchema = z
  .object({
    enabled: z.boolean(),
    name: z.string().trim().max(64),
    start: z.date().optional(),
    end: z.date().optional(),
    tiers: z.array(tierSchema),
  })
  .superRefine((values, ctx) => {
    if (values.start && values.end && values.end < values.start) {
      ctx.addIssue({
        code: 'custom',
        path: ['end'],
        message: 'The end time must be after the start time',
      })
    }
    const amounts = values.tiers.map((tier) => tier.amount)
    if (new Set(amounts).size !== amounts.length) {
      ctx.addIssue({
        code: 'custom',
        path: ['tiers'],
        message: 'Each tier needs a different amount',
      })
    }
    if (!values.enabled) return
    if (!values.start) {
      ctx.addIssue({
        code: 'custom',
        path: ['start'],
        message: 'Set when the promotion starts',
      })
    }
    if (!values.end) {
      ctx.addIssue({
        code: 'custom',
        path: ['end'],
        message: 'Set when the promotion ends',
      })
    }
    if (values.tiers.length === 0) {
      ctx.addIssue({
        code: 'custom',
        path: ['tiers'],
        message: 'Add at least one tier',
      })
    }
  })

export type TopUpPromotionFormValues = z.infer<typeof topUpPromotionSchema>
export type TopUpPromotionTier = TopUpPromotionFormValues['tiers'][number]

export type TopUpPromotionSettingValues = {
  'topup_promotion_setting.enabled': boolean
  'topup_promotion_setting.name': string
  'topup_promotion_setting.start_time': number
  'topup_promotion_setting.end_time': number
  'topup_promotion_setting.tiers': string
}

export const EMPTY_TOPUP_PROMOTION_TIER: TopUpPromotionTier = {
  amount: 0,
  bonus_percent: 5,
}

function parseTiers(value: string): TopUpPromotionTier[] {
  try {
    const parsed: unknown = JSON.parse(value || '[]')
    if (!Array.isArray(parsed)) return []
    return parsed
      .map((item) => ({
        amount: Number(item?.amount),
        bonus_percent: Number(item?.bonus_percent),
      }))
      .filter(
        (tier) =>
          Number.isFinite(tier.amount) && Number.isFinite(tier.bonus_percent)
      )
  } catch {
    return []
  }
}

function sortTiers(tiers: TopUpPromotionTier[]): TopUpPromotionTier[] {
  return [...tiers].sort((a, b) => a.amount - b.amount)
}

function toDate(seconds: number): Date | undefined {
  return seconds > 0 ? new Date(seconds * 1000) : undefined
}

function toSeconds(date: Date | undefined): number {
  return date ? Math.floor(date.getTime() / 1000) : 0
}

export function toTopUpPromotionFormValues(
  settings: TopUpPromotionSettingValues
): TopUpPromotionFormValues {
  return {
    enabled: settings['topup_promotion_setting.enabled'],
    name: settings['topup_promotion_setting.name'],
    start: toDate(settings['topup_promotion_setting.start_time']),
    end: toDate(settings['topup_promotion_setting.end_time']),
    tiers: sortTiers(parseTiers(settings['topup_promotion_setting.tiers'])),
  }
}

/**
 * The option updates that save the changed values. The switch comes last, so
 * the promotion turns on with its period and tiers already in place.
 */
export function topUpPromotionOptionUpdates(
  values: TopUpPromotionFormValues,
  settings: TopUpPromotionSettingValues
): Array<{ key: keyof TopUpPromotionSettingValues; value: string | boolean }> {
  const next: TopUpPromotionSettingValues = {
    'topup_promotion_setting.enabled': values.enabled,
    'topup_promotion_setting.name': values.name.trim(),
    'topup_promotion_setting.start_time': toSeconds(values.start),
    'topup_promotion_setting.end_time': toSeconds(values.end),
    'topup_promotion_setting.tiers': JSON.stringify(sortTiers(values.tiers)),
  }
  const current: TopUpPromotionSettingValues = {
    ...settings,
    'topup_promotion_setting.tiers': JSON.stringify(
      sortTiers(parseTiers(settings['topup_promotion_setting.tiers']))
    ),
  }
  const order: Array<keyof TopUpPromotionSettingValues> = [
    'topup_promotion_setting.name',
    'topup_promotion_setting.start_time',
    'topup_promotion_setting.end_time',
    'topup_promotion_setting.tiers',
    'topup_promotion_setting.enabled',
  ]
  return order
    .filter((key) => next[key] !== current[key])
    .map((key) => {
      const value = next[key]
      return { key, value: typeof value === 'number' ? String(value) : value }
    })
}

/** The bonus a user who reaches the top tier holds in all, with its tier. */
export function topUpPromotionTopTier(
  tiers: TopUpPromotionTier[]
): { amount: number; bonus: number } | null {
  const valid = sortTiers(tiers).filter(
    (tier) => tier.amount > 0 && tier.bonus_percent > 0
  )
  const top = valid.at(-1)
  if (!top) return null
  const bonus = Math.max(
    ...valid.map((tier) => (tier.amount * tier.bonus_percent) / 100)
  )
  return { amount: top.amount, bonus: Math.round(bonus * 100) / 100 }
}
