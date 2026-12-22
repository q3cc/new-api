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
import { X } from 'lucide-react'
import { lazy, Suspense } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { useFestiveTheme } from '@/context/festive-theme-provider'

function Nothing() {
  return null
}

// Loaded only while a holiday look is on. A failed download must not take the
// page down with it, so it falls back to no decorations.
const Decorations = lazy(() =>
  import('./decorations').then(
    (module) => ({ default: module.Decorations }),
    () => ({ default: Nothing })
  )
)
const GreetingBanner = lazy(() =>
  import('./greeting-banner').then(
    (module) => ({ default: module.GreetingBanner }),
    () => ({ default: Nothing })
  )
)

/** Holiday decorations for the whole app, chosen by the current page. */
export function FestiveLayer() {
  const { t } = useTranslation()
  const festive = useFestiveTheme()
  if (!festive.theme) return null

  return (
    <>
      <Suspense fallback={null}>
        <Decorations />
      </Suspense>
      {festive.preview ? (
        <Button
          size='sm'
          className='fixed bottom-4 left-1/2 z-50 -translate-x-1/2 shadow-lg'
          onClick={festive.stopPreview}
        >
          <X data-icon='inline-start' />
          {t('Exit preview')}
        </Button>
      ) : null}
    </>
  )
}

export function FestiveGreeting() {
  const festive = useFestiveTheme()
  if (!festive.theme) return null

  return (
    <Suspense fallback={null}>
      <GreetingBanner />
    </Suspense>
  )
}
