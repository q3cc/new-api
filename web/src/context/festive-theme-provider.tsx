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
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from 'react'

import { useMediaQuery } from '@/hooks/use-media-query'
import { useStatus } from '@/hooks/use-status'
import {
  activeFestivePeriod,
  celebratedYear,
  nextFestiveChange,
  parseFestivePeriods,
  parseFestiveThemeStatus,
  type FestivePeriod,
  type FestiveTheme,
} from '@/lib/festive-theme'
import {
  readThemePreference,
  THEME_STORAGE_KEYS,
  writeThemePreference,
} from '@/lib/theme-storage'

const PREVIEW_STORAGE_KEY = 'newapi:festive-preview:v1'
const FESTIVE_PREFERENCES: ReadonlySet<'on' | 'off'> = new Set(['on', 'off'])
const NO_PERIODS: FestivePeriod[] = []
/**
 * Long waits are split. Browsers overflow timers past 24.8 days, and a timer
 * stands still while the computer sleeps, so one long wait would end late.
 */
const MAX_WAIT_MS = 10 * 60 * 1000

export type FestivePreview = { period: FestivePeriod; effects: boolean }

type FestiveThemeContextType = {
  /** The holiday look on screen now, or null for the ordinary one. */
  theme: FestiveTheme | null
  /** The year being welcomed while the New Year look is on screen. */
  newYear: number | null
  /** Whether decorations may move. */
  effects: boolean
  /** Whether a holiday period is running or ahead, so the switch matters. */
  available: boolean
  enabled: boolean
  setEnabled: (enabled: boolean) => void
  /**
   * Whether switching decorations on or off shows at once: a period is running
   * and no preview covers it.
   */
  switchable: boolean
  /** Whether the built-in home page, which is dark in both modes, is open. */
  homeScene: boolean
  setHomeScene: (homeScene: boolean) => void
  preview: FestivePreview | null
  startPreview: (preview: FestivePreview) => void
  stopPreview: () => void
}

const FestiveThemeContext = createContext<FestiveThemeContextType>({
  theme: null,
  newYear: null,
  effects: false,
  available: false,
  enabled: true,
  setEnabled: () => {},
  switchable: false,
  homeScene: false,
  setHomeScene: () => {},
  preview: null,
  startPreview: () => {},
  stopPreview: () => {},
})

/** sessionStorage keeps a preview to its own tab, across reloads and sign-out. */
function readPreview(): FestivePreview | null {
  try {
    const raw = JSON.parse(
      window.sessionStorage.getItem(PREVIEW_STORAGE_KEY) ?? 'null'
    ) as { period?: unknown; effects?: unknown } | null
    const [period] = parseFestivePeriods([raw?.period])
    return period ? { period, effects: raw?.effects !== false } : null
  } catch {
    return null
  }
}

function writePreview(preview: FestivePreview | null): void {
  try {
    if (preview) {
      window.sessionStorage.setItem(
        PREVIEW_STORAGE_KEY,
        JSON.stringify(preview)
      )
    } else {
      window.sessionStorage.removeItem(PREVIEW_STORAGE_KEY)
    }
  } catch {
    // The preview still works until the page reloads.
  }
}

/** The period in effect, re-read at each boundary while the page stays open. */
function useActiveFestivePeriod(
  periods: FestivePeriod[]
): FestivePeriod | null {
  const subscribe = useCallback(
    (onChange: () => void) => {
      let timer: number | undefined
      const schedule = () => {
        window.clearTimeout(timer)
        const next = nextFestiveChange(periods, Date.now())
        if (next === null) return
        timer = window.setTimeout(
          () => {
            onChange()
            schedule()
          },
          Math.min(next - Date.now(), MAX_WAIT_MS)
        )
      }
      // A tab that stayed in front through a sleep only gets a focus event.
      const onReturn = () => {
        if (document.hidden) return
        onChange()
        schedule()
      }
      schedule()
      document.addEventListener('visibilitychange', onReturn)
      window.addEventListener('focus', onReturn)
      return () => {
        window.clearTimeout(timer)
        document.removeEventListener('visibilitychange', onReturn)
        window.removeEventListener('focus', onReturn)
      }
    },
    [periods]
  )
  return useSyncExternalStore(subscribe, () =>
    activeFestivePeriod(periods, Date.now())
  )
}

export function FestiveThemeProvider(props: { children: React.ReactNode }) {
  const { status } = useStatus()
  const rawFestiveTheme = status?.festive_theme
  const siteTheme = useMemo(
    () => parseFestiveThemeStatus(rawFestiveTheme),
    [rawFestiveTheme]
  )
  const activePeriod = useActiveFestivePeriod(siteTheme?.periods ?? NO_PERIODS)
  const reducedMotion = useMediaQuery('(prefers-reduced-motion: reduce)')
  const [preference, setPreference] = useState<'on' | 'off'>(() =>
    readThemePreference(THEME_STORAGE_KEYS.festive, FESTIVE_PREFERENCES, 'on')
  )
  const [preview, setPreview] = useState(readPreview)
  const [homeScene, setHomeScene] = useState(false)
  const enabled = preference === 'on'

  const setEnabled = useCallback((next: boolean) => {
    setPreference(next ? 'on' : 'off')
    writeThemePreference(THEME_STORAGE_KEYS.festive, next ? null : 'off')
  }, [])

  const startPreview = useCallback((next: FestivePreview) => {
    setPreview(next)
    writePreview(next)
  }, [])

  const stopPreview = useCallback(() => {
    setPreview(null)
    writePreview(null)
  }, [])

  let period = enabled ? activePeriod : null
  let siteEffects = siteTheme?.effects ?? false
  if (preview) {
    period = preview.period
    siteEffects = preview.effects
  }
  // Expired periods stay in the status, so look for one that is not over yet.
  // Each boundary re-renders this provider, which keeps the answer current.
  const available =
    nextFestiveChange(siteTheme?.periods ?? NO_PERIODS, Date.now()) !== null
  const switchable = activePeriod !== null && !preview
  const effects = siteEffects && !reducedMotion

  const value = useMemo<FestiveThemeContextType>(
    () => ({
      theme: period?.theme ?? null,
      newYear: period?.theme === 'new_year' ? celebratedYear(period) : null,
      effects,
      available,
      enabled,
      setEnabled,
      switchable,
      homeScene,
      setHomeScene,
      preview,
      startPreview,
      stopPreview,
    }),
    [
      period,
      effects,
      available,
      enabled,
      setEnabled,
      switchable,
      homeScene,
      setHomeScene,
      preview,
      startPreview,
      stopPreview,
    ]
  )

  return (
    <FestiveThemeContext.Provider value={value}>
      {props.children}
    </FestiveThemeContext.Provider>
  )
}

// eslint-disable-next-line react-refresh/only-export-components
export function useFestiveTheme() {
  return useContext(FestiveThemeContext)
}

/** Called by the built-in home page to get the full scene while it is open. */
// eslint-disable-next-line react-refresh/only-export-components
export function useFestiveHomeScene(): void {
  const { setHomeScene } = useFestiveTheme()
  useEffect(() => {
    setHomeScene(true)
    return () => setHomeScene(false)
  }, [setHomeScene])
}
