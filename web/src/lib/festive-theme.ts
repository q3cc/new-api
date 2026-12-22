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
/** Holiday themes, in the order the admin settings list them. */
export const FESTIVE_THEMES = ['christmas', 'new_year'] as const

export type FestiveTheme = (typeof FESTIVE_THEMES)[number]

/** A period in unix seconds; both ends are part of it. */
export type FestivePeriod = {
  theme: FestiveTheme
  start_time: number
  end_time: number
}

export type FestiveThemeStatus = {
  effects: boolean
  periods: FestivePeriod[]
}

function isFestiveTheme(value: unknown): value is FestiveTheme {
  return FESTIVE_THEMES.some((theme) => theme === value)
}

/** Keeps the usable periods of an API payload, sorted by start time. */
export function parseFestivePeriods(value: unknown): FestivePeriod[] {
  if (!Array.isArray(value)) return []
  return value
    .map((item) => ({
      theme: item?.theme as unknown,
      start_time: Number(item?.start_time),
      end_time: Number(item?.end_time),
    }))
    .filter(
      (period): period is FestivePeriod =>
        isFestiveTheme(period.theme) &&
        period.start_time > 0 &&
        period.end_time > period.start_time
    )
    .sort((a, b) => a.start_time - b.start_time)
}

/** Reads `festive_theme` from `/api/status`; it is absent while the feature is off. */
export function parseFestiveThemeStatus(
  value: unknown
): FestiveThemeStatus | null {
  if (typeof value !== 'object' || value === null) return null
  const raw = value as { effects?: unknown; periods?: unknown }
  const periods = parseFestivePeriods(raw.periods)
  if (periods.length === 0) return null
  return { effects: raw.effects !== false, periods }
}

/** Holidays follow Beijing time wherever the browser is. It has no summer time. */
const BEIJING_OFFSET_MS = 8 * 60 * 60 * 1000

/** Shifts a moment so that the UTC getters read the Beijing clock. */
function toBeijingClock(date: Date): Date {
  return new Date(date.getTime() + BEIJING_OFFSET_MS)
}

/** Takes the same arguments as `Date.UTC`, read on the Beijing clock. */
export function beijingDate(...clock: Parameters<typeof Date.UTC>): Date {
  return new Date(Date.UTC(...clock) - BEIJING_OFFSET_MS)
}

export function beijingYear(date: Date): number {
  return toBeijingClock(date).getUTCFullYear()
}

/** For example `2026-12-24 00:00:00`. */
export function formatBeijingTime(date: Date): string {
  return toBeijingClock(date).toISOString().slice(0, 19).replace('T', ' ')
}

export function isOnBeijingTime(date: Date): boolean {
  return date.getTimezoneOffset() * 60 * 1000 === -BEIJING_OFFSET_MS
}

export function activeFestivePeriod(
  periods: FestivePeriod[],
  nowMs: number
): FestivePeriod | null {
  const now = Math.floor(nowMs / 1000)
  return (
    periods.find(
      (period) => period.start_time <= now && now <= period.end_time
    ) ?? null
  )
}

/** When `activeFestivePeriod` next gives a different answer, in milliseconds. */
export function nextFestiveChange(
  periods: FestivePeriod[],
  nowMs: number
): number | null {
  const changes = periods
    // The end second still belongs to the period, so it is over one later.
    .flatMap((period) => [period.start_time, period.end_time + 1])
    .map((seconds) => seconds * 1000)
    .filter((at) => at > nowMs)
  return changes.length > 0 ? Math.min(...changes) : null
}

/** The year a New Year period welcomes: the January 1 nearest to its end. */
export function celebratedYear(period: FestivePeriod): number {
  const end = toBeijingClock(new Date(period.end_time * 1000))
  return end.getUTCMonth() >= 6
    ? end.getUTCFullYear() + 1
    : end.getUTCFullYear()
}
