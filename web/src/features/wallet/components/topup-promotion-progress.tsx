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
import { Gift } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Progress } from '@/components/ui/progress'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestamp } from '@/lib/format'
import { cn } from '@/lib/utils'

import { getTopUpPromotionStanding } from '../lib/topup-promotion'
import type { TopUpPromotionProgress } from '../types'

interface TopUpPromotionProgressBarProps {
  promotion?: TopUpPromotionProgress
  /** Shows amounts in the same unit as the preset amounts */
  usdExchangeRate: number
}

/**
 * The caller's progress in the running top-up promotion: how much they have
 * topped up in the period, the tiers along the way and what the next tier
 * adds. Renders nothing when no promotion is running.
 */
export function TopUpPromotionProgressBar(
  props: TopUpPromotionProgressBarProps
) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const promotion = props.promotion
  const tiers = promotion?.tiers ?? []
  if (!promotion?.active || tiers.length === 0) return null

  const standing = getTopUpPromotionStanding(tiers, promotion.paid_amount)
  const title = promotion.name || t('Top-up bonus')
  const amount = (value: number) =>
    formatNumber(value * props.usdExchangeRate, locale)
  const columns = {
    gridTemplateColumns: `repeat(${tiers.length}, minmax(0, 1fr))`,
  }

  return (
    <section
      aria-label={title}
      className='space-y-2 rounded-lg border border-amber-200 bg-amber-50/60 p-3 sm:p-4 dark:border-amber-500/30 dark:bg-amber-500/5'
    >
      <div className='flex flex-wrap items-center justify-between gap-x-3 gap-y-1'>
        <div className='flex items-center gap-2'>
          <Gift
            className='h-4 w-4 text-amber-600 dark:text-amber-400'
            aria-hidden='true'
          />
          <span className='text-sm font-semibold'>{title}</span>
        </div>
        {promotion.end_time ? (
          <span className='text-muted-foreground text-xs'>
            {t('Ends {{time}}', { time: formatTimestamp(promotion.end_time) })}
          </span>
        ) : null}
      </div>
      <p className='text-sm'>
        {t('Topped up {{paid}} in the promotion, bonus received {{bonus}}', {
          paid: amount(promotion.paid_amount),
          bonus: amount(promotion.bonus_amount),
        })}
      </p>
      <div className='relative'>
        <Progress
          value={standing.percent}
          aria-label={t('Top-up bonus progress')}
          className='[&_[data-slot=progress-indicator]]:bg-amber-500 [&_[data-slot=progress-track]]:h-2'
        />
        {/* Separators between the evenly spaced tiers. */}
        <div
          aria-hidden='true'
          className='pointer-events-none absolute inset-0 grid'
          style={columns}
        >
          {tiers.map((tier, index) => (
            <span
              key={tier.amount}
              className={cn(
                index < tiers.length - 1 && 'border-background border-r-2'
              )}
            />
          ))}
        </div>
      </div>
      <ol
        className='grid gap-1 text-[11px] leading-tight sm:text-xs'
        style={columns}
      >
        {tiers.map((tier) => (
          <li
            key={tier.amount}
            className={cn(
              'text-right',
              promotion.paid_amount >= tier.amount
                ? 'font-medium text-amber-700 dark:text-amber-400'
                : 'text-muted-foreground'
            )}
          >
            <div>{amount(tier.amount)}</div>
            <div>{t('Bonus {{bonus}}', { bonus: amount(tier.bonus) })}</div>
          </li>
        ))}
      </ol>
      <p className='text-muted-foreground text-xs'>
        {standing.next
          ? t(
              'Top up {{remaining}} more to reach {{amount}} for a total bonus of {{bonus}}',
              {
                remaining: amount(standing.remaining),
                amount: amount(standing.next.amount),
                bonus: amount(standing.next.bonus),
              }
            )
          : t('Top tier reached, all bonuses received')}
      </p>
    </section>
  )
}
