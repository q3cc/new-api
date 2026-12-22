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
import { useRouterState } from '@tanstack/react-router'

import { useFestiveTheme } from '@/context/festive-theme-provider'
import { useTheme } from '@/context/theme-provider'
import type { FestiveTheme } from '@/lib/festive-theme'

import '@/styles/festive.css'

import { FestiveCanvas } from './festive-canvas'
import { Garland } from './garland'
import { HangingOrnaments } from './hanging-ornaments'
import type { FestiveEffect } from './particles'
import { Scenery } from './scenery'

/**
 * Working pages stay `quiet`: they only get the string lights. So does a home
 * page with custom content, where snow could cover text on any background.
 */
type Scene = 'home' | 'auth' | 'quiet'

function useScene(): Scene {
  const { homeScene } = useFestiveTheme()
  const onAuthPage = useRouterState({
    select: (state) =>
      state.matches.some((match) => match.routeId.startsWith('/(auth)')),
  })
  if (homeScene) return 'home'
  return onAuthPage ? 'auth' : 'quiet'
}

function sceneEffect(theme: FestiveTheme, onDarkPage: boolean): FestiveEffect {
  if (theme === 'christmas') return 'snow'
  // Fireworks need a dark sky; a light page gets falling paper instead.
  return onDarkPage ? 'fireworks' : 'confetti'
}

export function Decorations() {
  const festive = useFestiveTheme()
  const { resolvedTheme } = useTheme()
  const scene = useScene()
  if (!festive.theme) return null

  return (
    <div
      aria-hidden='true'
      className='festive-layer'
      data-scene={scene}
      data-theme={festive.theme}
      data-still={festive.effects ? undefined : true}
    >
      {scene === 'auth' ? <Scenery theme={festive.theme} /> : null}
      {scene !== 'quiet' && festive.effects ? (
        <FestiveCanvas
          effect={sceneEffect(
            festive.theme,
            // The built-in home page is dark in both modes.
            scene === 'home' || resolvedTheme === 'dark'
          )}
        />
      ) : null}
      {scene === 'quiet' ? null : <HangingOrnaments theme={festive.theme} />}
      <Garland theme={festive.theme} />
    </div>
  )
}
