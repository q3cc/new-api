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
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import {
  activeFestivePeriod,
  beijingDate,
  celebratedYear,
  formatBeijingTime,
  isOnBeijingTime,
  nextFestiveChange,
  parseFestiveThemeStatus,
  type FestivePeriod,
} from '../festive-theme'

const CHRISTMAS: FestivePeriod = {
  theme: 'christmas',
  start_time: 1000,
  end_time: 2000,
}
const NEW_YEAR: FestivePeriod = {
  theme: 'new_year',
  start_time: 2001,
  end_time: 3000,
}
const PERIODS = [CHRISTMAS, NEW_YEAR]

describe('activeFestivePeriod', () => {
  test.each([
    ['the second before the start', 999_999, null],
    ['the start second', 1_000_000, CHRISTMAS],
    ['the last millisecond of the end second', 2_000_999, CHRISTMAS],
    ['the next holiday, one second later', 2_001_000, NEW_YEAR],
    ['after everything', 3_001_000, null],
  ])('%s', (_name, now, expected) => {
    expect(activeFestivePeriod(PERIODS, now)).toEqual(expected)
  })
})

describe('nextFestiveChange', () => {
  test.each([
    ['waits for the first start', 0, 1_000_000],
    ['waits until the end second is over', 1_000_000, 2_001_000],
    ['waits for the last end', 2_001_000, 3_001_000],
    ['has nothing left to wait for', 3_001_000, null],
  ])('%s', (_name, now, expected) => {
    expect(nextFestiveChange(PERIODS, now)).toBe(expected)
  })
})

describe('parseFestiveThemeStatus', () => {
  test.each([
    ['a missing field', undefined],
    ['null', null],
    ['no periods', { effects: true, periods: [] }],
    ['periods of the wrong type', { effects: true, periods: 'christmas' }],
    [
      'only unusable periods',
      {
        effects: true,
        periods: [
          null,
          { theme: 'easter', start_time: 1000, end_time: 2000 },
          { theme: 'christmas', start_time: 2000, end_time: 1000 },
          { theme: 'new_year', start_time: 0, end_time: 1000 },
        ],
      },
    ],
  ])('treats %s as no holiday theme', (_name, value) => {
    expect(parseFestiveThemeStatus(value)).toBeNull()
  })

  test('sorts the periods and keeps the effects switch', () => {
    expect(
      parseFestiveThemeStatus({
        effects: false,
        periods: [NEW_YEAR, CHRISTMAS],
      })
    ).toEqual({ effects: false, periods: PERIODS })
  })
})

// `TZ` moves this process to another time zone, as a visitor abroad would be.
describe.each(['America/Los_Angeles', 'Asia/Shanghai', 'Pacific/Auckland'])(
  'Beijing time from %s',
  (timeZone) => {
    beforeEach(() => {
      vi.stubEnv('TZ', timeZone)
    })
    afterEach(() => {
      vi.unstubAllEnvs()
    })

    test('reads and writes the Beijing clock', () => {
      const christmasEve = beijingDate(2026, 11, 24)

      expect(christmasEve.toISOString()).toBe('2026-12-23T16:00:00.000Z')
      expect(formatBeijingTime(christmasEve)).toBe('2026-12-24 00:00:00')
      expect(isOnBeijingTime(christmasEve)).toBe(timeZone === 'Asia/Shanghai')
    })

    test.each([
      ['ends in January', '2027-01-03T23:59:59+08:00', 2027],
      [
        'ends in the last second of December',
        '2026-12-31T23:59:59+08:00',
        2027,
      ],
      ['ends in the first hour of July', '2027-07-01T00:30:00+08:00', 2028],
      ['ends in the last hour of June', '2027-06-30T23:30:00+08:00', 2027],
    ])('welcomes the right year when the period %s', (_name, end, year) => {
      const end_time = Date.parse(end) / 1000

      expect(
        celebratedYear({
          theme: 'new_year',
          start_time: end_time - 3600,
          end_time,
        })
      ).toBe(year)
    })
  }
)
