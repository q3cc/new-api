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
import { PartyPopper } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Toggle } from '@/components/ui/toggle'
import { useFestiveTheme } from '@/context/festive-theme-provider'

/** Turns holiday decorations off for visitors who have no settings drawer. */
export function FestiveToggle(props: { className?: string }) {
  const { t } = useTranslation()
  const festive = useFestiveTheme()
  if (!festive.switchable) return null

  return (
    <Toggle
      size='lg'
      className={props.className}
      aria-label={t('Holiday decorations')}
      title={t('Holiday decorations')}
      pressed={festive.enabled}
      onPressedChange={festive.setEnabled}
    >
      <PartyPopper aria-hidden='true' />
    </Toggle>
  )
}
