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
import { useId } from 'react'

import type { FestiveTheme } from '@/lib/festive-theme'

const PINE = 'M0-92L20-60H11L30-32H17L38 0H-38L-17-32H-30L-11-60H-20Z'
/** Snow resting on the tips of the three tiers. */
const PINE_SNOW =
  'M0-92L10-76C5-73 3-78 0-75C-3-78-5-73-10-76Z' +
  'M-22-46L-30-32H-21C-19-36-20-40-22-46Z' +
  'M22-46L30-32H21C19-36 20-40 22-46Z' +
  'M-29-14L-38 0H-26C-24-5-26-9-29-14Z' +
  'M29-14L38 0H26C24-5 26-9 29-14Z'

const BACK_PINES = [
  { x: 80, y: 128, scale: 0.62 },
  { x: 150, y: 120, scale: 0.8 },
  { x: 330, y: 122, scale: 0.55 },
  { x: 1010, y: 112, scale: 0.55 },
  { x: 1250, y: 100, scale: 0.78 },
  { x: 1395, y: 112, scale: 0.6 },
]
const FRONT_PINES = [
  { x: 40, y: 186, scale: 1.1 },
  { x: 232, y: 176, scale: 0.92 },
  { x: 1160, y: 172, scale: 0.86 },
  { x: 1340, y: 182, scale: 1.16 },
]

function Pines(props: { trees: typeof BACK_PINES; className: string }) {
  return props.trees.map((tree) => (
    <g
      key={tree.x}
      transform={`translate(${tree.x} ${tree.y}) scale(${tree.scale})`}
    >
      <rect x={-4} y={-2} width={8} height={14} className='festive-trunk' />
      <path d={PINE} className={props.className} />
      <path d={PINE_SNOW} className='festive-snow-cap' />
    </g>
  ))
}

function WinterHills() {
  return (
    <>
      <path
        className='festive-hill-far'
        d='M0 132C160 88 300 108 460 128S800 150 980 116S1280 78 1440 112V240H0Z'
      />
      <Pines trees={BACK_PINES} className='festive-pine-far' />
      <path
        className='festive-hill-mid'
        d='M0 164C200 128 380 160 600 176S980 176 1140 154S1360 146 1440 160V240H0Z'
      />
      <g transform='translate(1066 142)'>
        <path className='festive-cabin' d='M-24 0H24V28H-24Z' />
        <path className='festive-roof' d='M-28 4L0-20L28 4Z' />
        <path
          className='festive-snow-cap'
          d='M-32 3L0-22L32 3L28 6L0-14L-28 6Z'
        />
        <path className='festive-cabin' d='M11-22H18V-7L11-13Z' />
        <rect className='festive-window' x={-16} y={8} width={10} height={10} />
        <rect className='festive-window' x={6} y={8} width={10} height={10} />
      </g>
      <Pines trees={FRONT_PINES} className='festive-pine-near' />
      <path
        className='festive-hill-near'
        d='M0 190C220 166 420 204 680 206S1180 172 1440 194V240H0Z'
      />
    </>
  )
}

const WAVE = 80

/** Overlapping ripples, the pattern on New Year paper and textiles. */
function GoldenWaves() {
  const id = useId()
  const ripple = (x: number, y: number) =>
    [40, 30, 20, 10].map((radius) => (
      <circle
        key={`${x}:${y}:${radius}`}
        cx={x}
        cy={y}
        r={radius}
        className='festive-ripple'
      />
    ))
  return (
    <>
      <defs>
        <pattern
          id={id}
          width={WAVE}
          height={WAVE / 2}
          patternUnits='userSpaceOnUse'
        >
          {ripple(0, WAVE / 4)}
          {ripple(WAVE, WAVE / 4)}
          {ripple(WAVE / 2, WAVE / 2)}
          {ripple(0, (WAVE * 3) / 4)}
          {ripple(WAVE, (WAVE * 3) / 4)}
        </pattern>
      </defs>
      <path
        className='festive-ridge-far'
        d='M0 150C120 96 210 92 330 130C420 80 540 74 660 126C760 92 860 96 960 134C1070 70 1190 74 1290 122C1350 102 1400 102 1440 112V240H0Z'
      />
      <path
        className='festive-ridge-near'
        d='M0 184C180 146 330 156 520 184S900 196 1080 170S1340 152 1440 172V240H0Z'
      />
      <path
        fill={`url(#${id})`}
        d='M0 184C180 146 330 156 520 184S900 196 1080 170S1340 152 1440 172V240H0Z'
      />
    </>
  )
}

/**
 * A quiet landscape along the bottom of the sign-in pages. Phones show only its
 * right end, where the cabin stands; the middle is kept plain for the form.
 */
export function Scenery(props: { theme: FestiveTheme }) {
  return (
    <svg
      className='festive-scenery'
      viewBox='0 0 1440 240'
      preserveAspectRatio='xMaxYMax slice'
    >
      {props.theme === 'christmas' ? <WinterHills /> : <GoldenWaves />}
    </svg>
  )
}
