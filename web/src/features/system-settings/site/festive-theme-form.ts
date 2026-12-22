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

import {
  beijingDate,
  beijingYear,
  FESTIVE_THEMES,
  parseFestivePeriods,
  type FestivePeriod,
  type FestiveTheme,
} from '@/lib/festive-theme'

const periodSchema = z.object({
  start: z.date().optional(),
  end: z.date().optional(),
})

export const festiveThemeSchema = z
  .object({
    enabled: z.boolean(),
    effects: z.boolean(),
    christmas: periodSchema,
    new_year: periodSchema,
  })
  .superRefine((values, ctx) => {
    for (const theme of FESTIVE_THEMES) {
      const { start, end } = values[theme]
      // Both empty skips the holiday; one empty is a mistake.
      if (!start !== !end) {
        ctx.addIssue({
          code: 'custom',
          path: [theme, start ? 'end' : 'start'],
          message: 'Set both the start and end time',
        })
      }
      if (start && end && end <= start) {
        ctx.addIssue({
          code: 'custom',
          path: [theme, 'end'],
          message: 'Each holiday theme period must end after it starts',
        })
      }
    }
    const periods = toFestivePeriods(values)
    if (
      periods.length === 2 &&
      periods[1].start_time <= periods[0].end_time &&
      periods[0].start_time <= periods[1].end_time
    ) {
      ctx.addIssue({
        code: 'custom',
        path: [periods[1].theme, 'start'],
        message: 'Holiday theme periods must not overlap',
      })
    }
    if (
      values.enabled &&
      FESTIVE_THEMES.every((theme) => !values[theme].start)
    ) {
      ctx.addIssue({
        code: 'custom',
        path: ['enabled'],
        message: 'Set at least one holiday period',
      })
    }
  })

export type FestiveThemeFormValues = z.infer<typeof festiveThemeSchema>

export type FestiveThemeSettingValues = {
  'festive_theme_setting.enabled': boolean
  'festive_theme_setting.effects': boolean
  'festive_theme_setting.periods': string
}

function toSeconds(date: Date): number {
  return Math.floor(date.getTime() / 1000)
}

/** The complete periods of the form, sorted by start time. */
export function toFestivePeriods(
  values: Pick<FestiveThemeFormValues, FestiveTheme>
): FestivePeriod[] {
  return FESTIVE_THEMES.flatMap((theme) => {
    const { start, end } = values[theme]
    if (!start || !end) return []
    return [{ theme, start_time: toSeconds(start), end_time: toSeconds(end) }]
  }).sort((a, b) => a.start_time - b.start_time)
}

function holidayDates(theme: FestiveTheme, year: number) {
  if (theme === 'christmas') {
    return {
      start: beijingDate(year, 11, 24),
      end: beijingDate(year, 11, 26, 23, 59, 59),
    }
  }
  return {
    start: beijingDate(year, 11, 31),
    end: beijingDate(year + 1, 0, 3, 23, 59, 59),
  }
}

/**
 * The usual dates, in Beijing time, of the holiday that is under way at `now`
 * or comes next.
 */
export function upcomingHoliday(theme: FestiveTheme, now: Date) {
  // Early January still belongs to the New Year period of the year before.
  const year = beijingYear(now) - 1
  return (
    [year, year + 1]
      .map((candidate) => holidayDates(theme, candidate))
      .find((dates) => dates.end >= now) ?? holidayDates(theme, year + 2)
  )
}

function parseSavedPeriods(value: string): FestivePeriod[] {
  try {
    return parseFestivePeriods(JSON.parse(value || '[]'))
  } catch {
    return []
  }
}

/** Saved periods, or the usual dates while none have ever been saved. */
export function toFestiveThemeFormValues(
  settings: FestiveThemeSettingValues,
  now: Date
): FestiveThemeFormValues {
  const saved = parseSavedPeriods(settings['festive_theme_setting.periods'])
  const datesOf = (theme: FestiveTheme) => {
    if (saved.length === 0) return upcomingHoliday(theme, now)
    const period = saved.find((item) => item.theme === theme)
    return {
      start: period && new Date(period.start_time * 1000),
      end: period && new Date(period.end_time * 1000),
    }
  }
  return {
    enabled: settings['festive_theme_setting.enabled'],
    effects: settings['festive_theme_setting.effects'],
    christmas: datesOf('christmas'),
    new_year: datesOf('new_year'),
  }
}

/**
 * The option updates that save the changed values. The switch comes last, so
 * the theme turns on with its periods already in place.
 */
export function festiveThemeOptionUpdates(
  values: FestiveThemeFormValues,
  settings: FestiveThemeSettingValues
): Array<{ key: keyof FestiveThemeSettingValues; value: string | boolean }> {
  const next: FestiveThemeSettingValues = {
    'festive_theme_setting.enabled': values.enabled,
    'festive_theme_setting.effects': values.effects,
    'festive_theme_setting.periods': JSON.stringify(toFestivePeriods(values)),
  }
  const current: FestiveThemeSettingValues = {
    ...settings,
    'festive_theme_setting.periods': JSON.stringify(
      parseSavedPeriods(settings['festive_theme_setting.periods'])
    ),
  }
  const order: Array<keyof FestiveThemeSettingValues> = [
    'festive_theme_setting.periods',
    'festive_theme_setting.effects',
    'festive_theme_setting.enabled',
  ]
  return order
    .filter((key) => next[key] !== current[key])
    .map((key) => ({ key, value: next[key] }))
}
