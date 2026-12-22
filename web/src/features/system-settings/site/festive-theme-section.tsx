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
import { zodResolver } from '@hookform/resolvers/zod'
import { useIsFetching } from '@tanstack/react-query'
import { Eye, EyeOff } from 'lucide-react'
import { useState } from 'react'
import { useForm, useWatch, type Control } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { DateTimePicker } from '@/components/datetime-picker'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Switch } from '@/components/ui/switch'
import { useFestiveTheme } from '@/context/festive-theme-provider'
import { useThemeCustomization } from '@/context/theme-customization-provider'
import {
  FESTIVE_THEMES,
  formatBeijingTime,
  isOnBeijingTime,
  type FestiveTheme,
} from '@/lib/festive-theme'

import {
  SettingsControlGroup,
  SettingsForm,
  SettingsFormGrid,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useUpdateOption } from '../hooks/use-update-option'
import {
  festiveThemeOptionUpdates,
  festiveThemeSchema,
  toFestivePeriods,
  toFestiveThemeFormValues,
  upcomingHoliday,
  type FestiveThemeFormValues,
  type FestiveThemeSettingValues,
} from './festive-theme-form'

const HOLIDAY_LABELS: Record<
  FestiveTheme,
  { titleKey: string; previewKey: string }
> = {
  christmas: { titleKey: 'Christmas', previewKey: 'Preview Christmas' },
  new_year: { titleKey: 'New Year', previewKey: 'Preview New Year' },
}

const PERIOD_ENDS = [
  { name: 'start', labelKey: 'Starts at' },
  { name: 'end', labelKey: 'Ends at' },
] as const

/** The same period on the Beijing clock, for a browser in another time zone. */
function BeijingPeriod(props: {
  control: Control<FestiveThemeFormValues>
  theme: FestiveTheme
}) {
  const { t } = useTranslation()
  const { start, end } = useWatch({
    control: props.control,
    name: props.theme,
  })
  if (!start || !end) return null
  if (isOnBeijingTime(start) && isOnBeijingTime(end)) return null

  return (
    <p className='text-muted-foreground text-sm'>
      {t('Beijing time: {{start}} to {{end}}', {
        start: formatBeijingTime(start),
        end: formatBeijingTime(end),
      })}
    </p>
  )
}

type FestiveThemeSectionProps = {
  defaultValues: FestiveThemeSettingValues
}

export function FestiveThemeSection(props: FestiveThemeSectionProps) {
  const { t } = useTranslation()
  const updateOption = useUpdateOption()
  const festive = useFestiveTheme()
  const { customization, defaults } = useThemeCustomization()
  // Fixed, so that the usual dates do not move while the form is open.
  const [openedAt] = useState(() => new Date())
  const savedValues = toFestiveThemeFormValues(props.defaultValues, openedAt)
  const form = useForm<FestiveThemeFormValues>({
    resolver: zodResolver(festiveThemeSchema),
    mode: 'onChange',
    defaultValues: savedValues,
  })
  // Unsaved edits win over a refetch. After a save, the settings are out of
  // date until its own refetch is done.
  const isRefetching = useIsFetching({ queryKey: ['system-options'] }) > 0
  useResetForm(
    form,
    form.formState.isDirty || isRefetching ? undefined : savedValues
  )

  const onSubmit = async (values: FestiveThemeFormValues) => {
    try {
      for (const update of festiveThemeOptionUpdates(
        values,
        props.defaultValues
      )) {
        await updateOption.mutateAsync(update)
      }
    } catch {
      // `useUpdateOption` has shown the error; the form keeps the edits.
      return
    }
    form.reset(values)
  }

  const togglePreview = (theme: FestiveTheme) => {
    if (festive.preview?.period.theme === theme) {
      festive.stopPreview()
      return
    }
    const values = form.getValues()
    const [period] = toFestivePeriods({
      christmas: {},
      new_year: {},
      [theme]:
        values[theme].start && values[theme].end
          ? values[theme]
          : upcomingHoliday(theme, new Date()),
    })
    festive.startPreview({ period, effects: values.effects })
  }

  return (
    <SettingsSection title={t('Holiday theme')}>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
            isSaveDisabled={!form.formState.isDirty}
            saveLabel='Save holiday theme settings'
          />
          <FormField
            control={form.control}
            name='enabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>{t('Enable holiday theme')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Everyone sees holiday colors and decorations during the periods below. Users who picked a color preset keep their colors.'
                    )}
                  </FormDescription>
                  <FormMessage />
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />
          <FormField
            control={form.control}
            name='effects'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>{t('Animated effects')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Falling snow, fireworks and twinkling lights. When off, only still decorations remain.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />
          {FESTIVE_THEMES.map((theme) => {
            const labels = HOLIDAY_LABELS[theme]
            const previewing = festive.preview?.period.theme === theme
            return (
              <SettingsControlGroup
                key={theme}
                role='group'
                aria-label={t(labels.titleKey)}
              >
                <div className='flex flex-wrap items-center justify-between gap-2'>
                  <h4 className='text-sm font-medium'>{t(labels.titleKey)}</h4>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    onClick={() => togglePreview(theme)}
                  >
                    {previewing ? (
                      <EyeOff data-icon='inline-start' />
                    ) : (
                      <Eye data-icon='inline-start' />
                    )}
                    {previewing ? t('Exit preview') : t(labels.previewKey)}
                  </Button>
                </div>
                <SettingsFormGrid>
                  {PERIOD_ENDS.map((end) => (
                    <FormField
                      key={end.name}
                      control={form.control}
                      name={`${theme}.${end.name}`}
                      render={({ field }) => (
                        <FormItem>
                          <FormLabel>{t(end.labelKey)}</FormLabel>
                          <FormControl>
                            <DateTimePicker
                              value={field.value}
                              onChange={(date) => {
                                field.onChange(date)
                                // The checks span both holidays, so a change
                                // here can clear an error over there.
                                void form.trigger()
                              }}
                            />
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                  ))}
                </SettingsFormGrid>
                <BeijingPeriod control={form.control} theme={theme} />
              </SettingsControlGroup>
            )
          })}
          <div className='text-muted-foreground grid gap-1 text-sm'>
            <p>
              {t(
                'Times are in this browser’s time zone, {{timeZone}}. Clear both times to skip a holiday.',
                { timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone }
              )}
            </p>
            <p>
              {t(
                'A preview shows only in this tab. Open the home page or sign out in this tab to see the full scene.'
              )}
            </p>
            {customization.preset !== defaults.preset ? (
              <p>
                {t(
                  'You picked a color preset, so a preview adds decorations without changing your colors.'
                )}
              </p>
            ) : null}
          </div>
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
