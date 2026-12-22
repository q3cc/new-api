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
import {
  QueryClient,
  QueryClientProvider,
  useQuery,
} from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import {
  festiveThemeOptionUpdates,
  festiveThemeSchema,
  toFestiveThemeFormValues,
  upcomingHoliday,
  type FestiveThemeFormValues,
  type FestiveThemeSettingValues,
} from '../festive-theme-form'
import { FestiveThemeSection } from '../festive-theme-section'

const NEVER_SAVED: FestiveThemeSettingValues = {
  'festive_theme_setting.enabled': false,
  'festive_theme_setting.effects': true,
  'festive_theme_setting.periods': '[]',
}

const beijing = (clock: string) => new Date(`${clock}+08:00`)

const VALUES: FestiveThemeFormValues = {
  enabled: true,
  effects: true,
  christmas: {
    start: beijing('2026-12-24T00:00:00'),
    end: beijing('2026-12-26T23:59:59'),
  },
  new_year: {
    start: beijing('2026-12-31T00:00:00'),
    end: beijing('2027-01-03T23:59:59'),
  },
}

const PERIODS = JSON.stringify([
  { theme: 'christmas', start_time: 1798041600, end_time: 1798300799 },
  { theme: 'new_year', start_time: 1798646400, end_time: 1798991999 },
])

afterEach(() => {
  vi.unstubAllEnvs()
})

// `TZ` moves this process to another time zone, as an admin abroad would be.
describe.each(['America/Los_Angeles', 'Asia/Shanghai', 'Pacific/Auckland'])(
  'usual dates from %s',
  (timeZone) => {
    beforeEach(() => {
      vi.stubEnv('TZ', timeZone)
    })

    test.each([
      ['mid-year', '2026-06-01T12:00:00', 2026, 2026],
      ['Christmas Day', '2026-12-25T12:00:00', 2026, 2026],
      ['between the holidays', '2026-12-28T12:00:00', 2027, 2026],
      ['the last second of New Year', '2027-01-03T23:59:59', 2027, 2026],
      ['the first second after New Year', '2027-01-04T00:00:00', 2027, 2027],
    ])(
      'follow the Beijing calendar on %s',
      (_name, now, christmas, newYear) => {
        expect(upcomingHoliday('christmas', beijing(now))).toEqual({
          start: beijing(`${christmas}-12-24T00:00:00`),
          end: beijing(`${christmas}-12-26T23:59:59`),
        })
        expect(upcomingHoliday('new_year', beijing(now))).toEqual({
          start: beijing(`${newYear}-12-31T00:00:00`),
          end: beijing(`${newYear + 1}-01-03T23:59:59`),
        })
      }
    )

    test('are saved as the same moments', () => {
      const values = toFestiveThemeFormValues(
        NEVER_SAVED,
        beijing('2026-12-22T12:00:00')
      )

      expect(values).toEqual({ ...VALUES, enabled: false })
      expect(
        festiveThemeOptionUpdates({ ...values, enabled: true }, NEVER_SAVED)[0]
      ).toEqual({ key: 'festive_theme_setting.periods', value: PERIODS })
    })
  }
)

test('a holiday left out of the saved periods stays empty', () => {
  const onlyNewYear = JSON.stringify([JSON.parse(PERIODS)[1]])

  expect(
    toFestiveThemeFormValues(
      { ...NEVER_SAVED, 'festive_theme_setting.periods': onlyNewYear },
      beijing('2026-12-22T12:00:00')
    )
  ).toMatchObject({
    christmas: { start: undefined, end: undefined },
    new_year: VALUES.new_year,
  })
})

describe('form checks', () => {
  const issuesOf = (values: Partial<FestiveThemeFormValues>) => {
    const result = festiveThemeSchema.safeParse({ ...VALUES, ...values })
    return (result.error?.issues ?? []).map((issue) => [
      issue.path.join('.'),
      issue.message,
    ])
  }

  test('accept both holidays, or one with the other cleared', () => {
    expect(issuesOf({})).toEqual([])
    expect(issuesOf({ christmas: {} })).toEqual([])
  })

  test.each([
    [
      'a missing end',
      { christmas: { start: beijing('2026-12-24T00:00:00') } },
      ['christmas.end', 'Set both the start and end time'],
    ],
    [
      'an end that is not after the start',
      {
        christmas: {
          start: beijing('2026-12-24T00:00:00'),
          end: beijing('2026-12-24T00:00:00'),
        },
      },
      ['christmas.end', 'Each holiday theme period must end after it starts'],
    ],
    [
      'periods that share one second',
      {
        christmas: {
          start: beijing('2026-12-24T00:00:00'),
          end: beijing('2026-12-31T00:00:00'),
        },
      },
      ['new_year.start', 'Holiday theme periods must not overlap'],
    ],
    [
      'being on without any period',
      { christmas: {}, new_year: {} },
      ['enabled', 'Set at least one holiday period'],
    ],
  ])('reject %s', (_name, values, issue) => {
    expect(issuesOf(values)).toEqual([issue])
  })
})

describe('option updates', () => {
  test('switch the theme on after its periods and effects', () => {
    expect(
      festiveThemeOptionUpdates({ ...VALUES, effects: false }, NEVER_SAVED)
    ).toEqual([
      { key: 'festive_theme_setting.periods', value: PERIODS },
      { key: 'festive_theme_setting.effects', value: false },
      { key: 'festive_theme_setting.enabled', value: true },
    ])
  })

  test('leave out what did not change', () => {
    const saved = {
      'festive_theme_setting.enabled': true,
      'festive_theme_setting.effects': true,
      'festive_theme_setting.periods': PERIODS,
    }
    expect(festiveThemeOptionUpdates(VALUES, saved)).toEqual([])
    expect(
      festiveThemeOptionUpdates({ ...VALUES, enabled: false }, saved)
    ).toEqual([{ key: 'festive_theme_setting.enabled', value: false }])
  })
})

const OPTIONS_KEY = ['system-options']

/** Feeds the section from the settings query, as the settings page does. */
function Fixture() {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  const [renders, setRenders] = useState(0)
  const { data } = useQuery({
    queryKey: OPTIONS_KEY,
    queryFn: async () => ({ ...server }),
    initialData: { ...server },
    staleTime: Infinity,
  })
  return (
    <>
      <div ref={setContainer} />
      <button type='button' onClick={() => setRenders(renders + 1)}>
        Render again
      </button>
      <SettingsPageProvider actionsContainer={container}>
        <FestiveThemeSection defaultValues={{ ...data }} />
      </SettingsPageProvider>
    </>
  )
}

/** The settings the server holds; `api.put` changes them. */
let server: FestiveThemeSettingValues
let refusedKey: string | null

describe('settings section', () => {
  let client: QueryClient

  async function renderSection() {
    client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    })
    const router = createRouter({
      routeTree: createRootRoute({ component: Fixture }),
      history: createMemoryHistory({ initialEntries: ['/'] }),
    })
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    )
    return screen.findByRole('switch', { name: 'Enable holiday theme' })
  }

  const saveButton = () =>
    screen.getByRole('button', { name: 'Save holiday theme settings' })
  const effectsSwitch = () =>
    screen.getByRole('switch', { name: 'Animated effects' })
  const savedKeys = () =>
    vi
      .mocked(api.put)
      .mock.calls.map(([, body]) => (body as { key: string }).key)

  async function save() {
    await waitFor(() => expect(saveButton()).toBeEnabled())
    fireEvent.click(saveButton())
  }

  beforeEach(() => {
    server = NEVER_SAVED
    refusedKey = null
    vi.spyOn(api, 'put').mockImplementation(async (_url, body) => {
      const { key, value } = body as { key: string; value: string | boolean }
      if (key === refusedKey) {
        return { data: { success: false, message: 'Refused' } }
      }
      server = { ...server, [key]: value }
      return { data: { success: true } }
    })
  })
  afterEach(cleanup)

  test('saves the usual dates first and the switch last', async () => {
    const enabled = await renderSection()
    fireEvent.click(enabled)
    await save()

    await waitFor(() => expect(saveButton()).toBeDisabled())
    expect(savedKeys()).toEqual([
      'festive_theme_setting.periods',
      'festive_theme_setting.enabled',
    ])
    expect(enabled).toBeChecked()
  })

  test('leaves the switch off when the server refuses the periods', async () => {
    refusedKey = 'festive_theme_setting.periods'
    fireEvent.click(await renderSection())
    await save()

    await waitFor(() => expect(savedKeys()).toHaveLength(1))
    await waitFor(() => expect(saveButton()).toBeEnabled())
    expect(savedKeys()).toEqual(['festive_theme_setting.periods'])
  })

  test('keeps the edits when only the switch is refused, and saves just that next', async () => {
    refusedKey = 'festive_theme_setting.enabled'
    const enabled = await renderSection()
    fireEvent.click(enabled)
    fireEvent.click(effectsSwitch())
    await save()
    await waitFor(() => expect(savedKeys()).toHaveLength(3))
    await waitFor(() =>
      expect(client.getQueryData(OPTIONS_KEY)).toEqual({
        'festive_theme_setting.periods':
          server['festive_theme_setting.periods'],
        'festive_theme_setting.effects': false,
        'festive_theme_setting.enabled': false,
      })
    )
    expect(client.isFetching()).toBe(0)

    expect(enabled).toBeChecked()
    expect(effectsSwitch()).not.toBeChecked()
    refusedKey = null
    vi.mocked(api.put).mockClear()
    await save()
    await waitFor(() => expect(saveButton()).toBeDisabled())
    expect(savedKeys()).toEqual(['festive_theme_setting.enabled'])
  })

  test('keeps unsaved edits when the page renders again', async () => {
    const enabled = await renderSection()
    fireEvent.click(enabled)

    fireEvent.click(screen.getByRole('button', { name: 'Render again' }))

    expect(enabled).toBeChecked()
    await waitFor(() => expect(saveButton()).toBeEnabled())
  })

  test('takes over settings saved elsewhere while nothing is edited', async () => {
    const enabled = await renderSection()
    server = {
      'festive_theme_setting.enabled': true,
      'festive_theme_setting.effects': false,
      'festive_theme_setting.periods': PERIODS,
    }

    await act(() => client.invalidateQueries({ queryKey: OPTIONS_KEY }))

    await waitFor(() => expect(enabled).toBeChecked())
    expect(effectsSwitch()).not.toBeChecked()
  })

  test('shows an error and saves nothing while a time is missing', async () => {
    fireEvent.click(await renderSection())
    const christmas = screen.getByRole('group', { name: 'Christmas' })
    const [clearStart] = within(christmas).getAllByRole('button', {
      name: /clear/i,
    })
    fireEvent.click(clearStart)
    fireEvent.click(saveButton())

    expect(
      await within(christmas).findByText('Set both the start and end time')
    ).toBeInTheDocument()
    expect(api.put).not.toHaveBeenCalled()
  })

  test('names the time zone and adds Beijing time when the browser is elsewhere', async () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    server = { ...NEVER_SAVED, 'festive_theme_setting.periods': PERIODS }
    await renderSection()

    expect(
      screen.getByText(/time zone, America.*Los_Angeles/)
    ).toBeInTheDocument()
    expect(
      within(screen.getByRole('group', { name: 'Christmas' })).getByText(
        'Beijing time: 2026-12-24 00:00:00 to 2026-12-26 23:59:59'
      )
    ).toBeInTheDocument()
    expect(
      within(screen.getByRole('group', { name: 'New Year' })).getByText(
        'Beijing time: 2026-12-31 00:00:00 to 2027-01-03 23:59:59'
      )
    ).toBeInTheDocument()
  })

  test('leaves the extra line out when the browser is on Beijing time', async () => {
    vi.stubEnv('TZ', 'Asia/Shanghai')
    await renderSection()

    expect(screen.getByText(/time zone, Asia.*Shanghai/)).toBeInTheDocument()
    expect(screen.queryByText(/Beijing time/)).toBeNull()
  })
})
