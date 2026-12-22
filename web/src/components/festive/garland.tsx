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
import { useId, type ReactNode } from 'react'

import type { FestiveTheme } from '@/lib/festive-theme'

const SWAG = 120
const TILE = SWAG * 2
const TILE_HEIGHT = 44
const WIRE_TOP = 3
const WIRE_SAG = 14

const WIRE_CONTROL = WIRE_TOP + WIRE_SAG * 2
const WIRE = `M0 ${WIRE_TOP}Q${SWAG / 2} ${WIRE_CONTROL} ${SWAG} ${WIRE_TOP}Q${SWAG * 1.5} ${WIRE_CONTROL} ${TILE} ${WIRE_TOP}`

const BULB_COLORS = ['#e5383b', '#ffc94d', '#35a566', '#fff1cf']
const BULBS = Array.from({ length: 8 }, (_, index) => {
  const x = 15 + index * 30
  return { x, y: wireY(x), color: BULB_COLORS[index % BULB_COLORS.length] }
})
const LANTERNS = [SWAG / 2, SWAG * 1.5].map((x) => ({ x, y: wireY(x) }))
const KNOTS = [24, 96, 144, 216].map((x) => ({ x, y: wireY(x) }))

/** Height of the hanging wire at `x`: one shallow parabola per swag. */
function wireY(x: number): number {
  const t = (x % SWAG) / SWAG
  return WIRE_TOP + 4 * WIRE_SAG * t * (1 - t)
}

function Bulb(props: { x: number; y: number; color: string }) {
  return (
    <g transform={`translate(${props.x} ${props.y})`}>
      <rect x={-2} y={-1} width={4} height={4} rx={1} fill='#3d4a44' />
      <path
        d='M0 3C4.6 3 5 9.5 0 14C-5 9.5-4.6 3 0 3Z'
        fill={props.color}
        stroke='#000'
        strokeOpacity={0.12}
        strokeWidth={0.6}
      />
      <ellipse cx={-1.4} cy={6.4} rx={0.8} ry={1.6} fill='#fff' opacity={0.7} />
    </g>
  )
}

function SmallLantern(props: { x: number; y: number }) {
  return (
    <g transform={`translate(${props.x} ${props.y})`}>
      <path d='M0 0V4' stroke='#c98a1b' strokeWidth={1} />
      <ellipse cx={0} cy={10} rx={8} ry={6} fill='#d62f22' />
      <path
        d='M-3.4 4.6C-5 8-5 12-3.4 15.4M3.4 4.6C5 8 5 12 3.4 15.4M0 4V16'
        fill='none'
        stroke='#f7c04a'
        strokeWidth={0.7}
      />
      <rect x={-3.6} y={3.2} width={7.2} height={1.8} rx={0.6} fill='#e8a92f' />
      <rect x={-3.6} y={15} width={7.2} height={1.8} rx={0.6} fill='#e8a92f' />
      <path d='M-1.4 17V22M0 17V23.5M1.4 17V22' stroke='#e8a92f' />
    </g>
  )
}

/** One repeating strip; the wire and both sets of lights are laid over each other. */
function Strip(props: { className?: string; children: ReactNode }) {
  const id = useId()
  return (
    <svg className={props.className} width='100%' height={TILE_HEIGHT}>
      <defs>
        <pattern
          id={id}
          width={TILE}
          height={TILE_HEIGHT}
          patternUnits='userSpaceOnUse'
        >
          {props.children}
        </pattern>
      </defs>
      <rect width='100%' height={TILE_HEIGHT} fill={`url(#${id})`} />
    </svg>
  )
}

function Glow(props: { x: number; y: number; r: number; color: string }) {
  return (
    <>
      <circle
        cx={props.x}
        cy={props.y}
        r={props.r}
        fill={props.color}
        opacity={0.2}
      />
      <circle
        cx={props.x}
        cy={props.y}
        r={props.r * 0.62}
        fill={props.color}
        opacity={0.4}
      />
    </>
  )
}

/** String lights along the top edge. The two sets of lights glow in turn. */
export function Garland(props: { theme: FestiveTheme }) {
  const christmas = props.theme === 'christmas'
  const lights = christmas
    ? BULBS.map((bulb) => ({ ...bulb, y: bulb.y + 8, r: 10 }))
    : LANTERNS.map((lantern) => ({
        x: lantern.x,
        y: lantern.y + 10,
        r: 13,
        color: '#ff9d3d',
      }))

  return (
    <div className='festive-garland'>
      {[0, 1].map((set) => (
        <Strip key={set} className='festive-garland-glow'>
          {lights
            .filter((_, index) => index % 2 === set)
            .map((light) => (
              <Glow key={light.x} {...light} />
            ))}
        </Strip>
      ))}
      <Strip>
        <path
          d={WIRE}
          fill='none'
          stroke={christmas ? '#2f6b4b' : '#d39a2d'}
          strokeWidth={1.4}
        />
        {christmas ? (
          BULBS.map((bulb) => <Bulb key={bulb.x} {...bulb} />)
        ) : (
          <>
            {KNOTS.map((knot) => (
              <path
                key={knot.x}
                transform={`translate(${knot.x} ${knot.y + 1})`}
                d='M0-3.6L1.1-1.1L3.6 0L1.1 1.1L0 3.6L-1.1 1.1L-3.6 0L-1.1-1.1Z'
                fill='#f0b437'
              />
            ))}
            {LANTERNS.map((lantern) => (
              <SmallLantern key={lantern.x} {...lantern} />
            ))}
          </>
        )}
      </Strip>
    </div>
  )
}
