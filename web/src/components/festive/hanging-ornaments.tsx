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
import type { FestiveTheme } from '@/lib/festive-theme'

function Bauble(props: { color: string; band: string }) {
  return (
    <svg viewBox='0 0 48 58' className='w-full'>
      <path
        d='M24 2a4 4 0 0 1 0 8a4 4 0 0 1 0-8Z'
        fill='none'
        stroke='#d8a53a'
        strokeWidth={1.6}
      />
      <rect x={18} y={9} width={12} height={6} rx={1.6} fill='#d8a53a' />
      <circle cx={24} cy={35} r={21} fill={props.color} />
      <path
        d='M3.6 31C12 37 19 27 27 32S40 37 44.6 31.6V39C38 44 32 35 24 39.6S9 43 3.6 38.6Z'
        fill={props.band}
        opacity={0.9}
      />
      <ellipse
        cx={16}
        cy={24}
        rx={4}
        ry={6.5}
        transform='rotate(35 16 24)'
        fill='#fff'
        opacity={0.5}
      />
    </svg>
  )
}

function Lantern() {
  return (
    <svg viewBox='0 0 60 104' className='w-full'>
      <ellipse cx={30} cy={34} rx={27} ry={22} fill='#cf2a1e' />
      <ellipse cx={30} cy={34} rx={17} ry={22} fill='#e23c2b' />
      <ellipse cx={30} cy={34} rx={7} ry={22} fill='#f05a3d' />
      <path
        d='M30 12V56M20 13.4C10.6 24 10.6 44 20 54.6M40 13.4C49.4 24 49.4 44 40 54.6'
        fill='none'
        stroke='#f6c453'
        strokeWidth={1.1}
      />
      <rect x={18} y={8} width={24} height={6} rx={2} fill='#e2a22b' />
      <rect x={18} y={54} width={24} height={6} rx={2} fill='#e2a22b' />
      <path d='M30 60V68' stroke='#e2a22b' strokeWidth={1.6} />
      <circle cx={30} cy={70} r={3.4} fill='#e2a22b' />
      <path
        d='M25 74V96M28.3 74V100M31.7 74V100M35 74V96'
        stroke='#d63324'
        strokeWidth={1.7}
        strokeLinecap='round'
      />
    </svg>
  )
}

/** Ornaments on threads from the top edge, for the roomy side margins. */
export function HangingOrnaments(props: { theme: FestiveTheme }) {
  if (props.theme === 'new_year') {
    return (
      <>
        <div className='festive-hanging festive-hanging-start'>
          <Lantern />
        </div>
        <div className='festive-hanging festive-hanging-end'>
          <Lantern />
        </div>
        <div className='festive-hanging festive-hanging-extra'>
          <Lantern />
        </div>
      </>
    )
  }
  return (
    <>
      <div className='festive-hanging festive-hanging-start'>
        <Bauble color='#c1272d' band='#f3c65a' />
      </div>
      <div className='festive-hanging festive-hanging-end'>
        <Bauble color='#1f7a4d' band='#f4ead2' />
      </div>
      <div className='festive-hanging festive-hanging-extra'>
        <Bauble color='#d79a2b' band='#fff3d6' />
      </div>
    </>
  )
}
