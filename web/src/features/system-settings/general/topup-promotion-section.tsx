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
import { Plus, Trash2 } from 'lucide-react'
import { useEffect } from 'react'
import { useFieldArray, useForm, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { DateTimePicker } from '@/components/datetime-picker'
import { Alert, AlertDescription } from '@/components/ui/alert'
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
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'

import {
  SettingsForm,
  SettingsFormGrid,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'
import {
  EMPTY_TOPUP_PROMOTION_TIER,
  topUpPromotionOptionUpdates,
  topUpPromotionSchema,
  topUpPromotionTopTier,
  toTopUpPromotionFormValues,
  type TopUpPromotionFormValues,
  type TopUpPromotionSettingValues,
} from './topup-promotion-form'

type TopUpPromotionSectionProps = {
  defaultValues: TopUpPromotionSettingValues
  complianceConfirmed?: boolean
}

function numberValue(value: string): number {
  const parsed = Number.parseFloat(value)
  return Number.isFinite(parsed) ? parsed : 0
}

export function TopUpPromotionSection(props: TopUpPromotionSectionProps) {
  const { t } = useTranslation()
  const updateOption = useUpdateOption()
  const complianceConfirmed = props.complianceConfirmed ?? true
  const form = useForm<TopUpPromotionFormValues>({
    resolver: zodResolver(topUpPromotionSchema),
    mode: 'onChange',
    defaultValues: toTopUpPromotionFormValues(props.defaultValues),
  })
  const tiers = useFieldArray({ control: form.control, name: 'tiers' })
  const watchedTiers = useWatch({ control: form.control, name: 'tiers' })
  const topTier = topUpPromotionTopTier(watchedTiers ?? [])

  useEffect(() => {
    form.reset(toTopUpPromotionFormValues(props.defaultValues))
  }, [props.defaultValues, form])

  const onSubmit = async (values: TopUpPromotionFormValues) => {
    for (const update of topUpPromotionOptionUpdates(
      values,
      props.defaultValues
    )) {
      await updateOption.mutateAsync(update)
    }
    form.reset(values)
  }

  const tiersError =
    form.formState.errors.tiers?.root ?? form.formState.errors.tiers

  return (
    <SettingsSection title={t('Top-up Promotion')}>
      {!complianceConfirmed ? (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Top-up promotions require compliance confirmation in Payment Gateway settings.'
            )}
          </AlertDescription>
        </Alert>
      ) : null}
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
            isSaveDisabled={!form.formState.isDirty}
            saveLabel='Save top-up promotion settings'
          />
          <FormField
            control={form.control}
            name='enabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>{t('Enable top-up promotion')}</FormLabel>
                  <FormDescription>
                    {t(
                      "Users receive gift credit as their paid top-ups in the period add up to each tier. Subscriptions don't count; the bonus counts as gift credit, deducted on refund."
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                    disabled={!complianceConfirmed && !field.value}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />
          <FormField
            control={form.control}
            name='name'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Promotion name')}</FormLabel>
                <FormControl>
                  <Input {...field} placeholder={t('e.g. Double 12')} />
                </FormControl>
                <FormDescription>
                  {t('Shown in the usage log entry of each bonus.')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
          <SettingsFormGrid>
            <FormField
              control={form.control}
              name='start'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Starts at')}</FormLabel>
                  <FormControl>
                    <DateTimePicker
                      value={field.value}
                      onChange={field.onChange}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='end'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Ends at')}</FormLabel>
                  <FormControl>
                    <DateTimePicker
                      value={field.value}
                      onChange={field.onChange}
                    />
                  </FormControl>
                  <FormDescription>
                    {t(
                      'Top-ups ordered between these times count, in this browser’s time zone.'
                    )}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          </SettingsFormGrid>
          <div className='grid gap-3'>
            <div>
              <FormLabel>{t('Tiers')}</FormLabel>
              <FormDescription>
                {t(
                  'Each tier is reached once the cumulative top-up amount, as users enter it when topping up, reaches its amount. Its bonus is that share of its amount, and only the difference from the tier below is added.'
                )}
              </FormDescription>
            </div>
            <ul className='grid gap-3'>
              {tiers.fields.map((tier, index) => (
                <li key={tier.id} className='flex items-start gap-2'>
                  <FormField
                    control={form.control}
                    name={`tiers.${index}.amount`}
                    render={({ field }) => (
                      <FormItem className='flex-1'>
                        <FormLabel>{t('Cumulative top-up')}</FormLabel>
                        <FormControl>
                          <Input
                            type='number'
                            min={0}
                            step={1}
                            {...field}
                            onChange={(e) => {
                              field.onChange(numberValue(e.target.value))
                              // The duplicate check spans every tier, so a
                              // change here can clear an error on the list.
                              void form.trigger('tiers')
                            }}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <FormField
                    control={form.control}
                    name={`tiers.${index}.bonus_percent`}
                    render={({ field }) => (
                      <FormItem className='flex-1'>
                        <FormLabel>{t('Bonus (%)')}</FormLabel>
                        <FormControl>
                          <Input
                            type='number'
                            min={0}
                            max={100}
                            step={0.1}
                            {...field}
                            onChange={(e) =>
                              field.onChange(numberValue(e.target.value))
                            }
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon-sm'
                    className='mt-6'
                    onClick={() => {
                      tiers.remove(index)
                      void form.trigger('tiers')
                    }}
                    aria-label={t('Remove tier')}
                  >
                    <Trash2 />
                  </Button>
                </li>
              ))}
            </ul>
            {tiersError?.message ? (
              <p className='text-destructive text-sm'>
                {t(tiersError.message)}
              </p>
            ) : null}
            <div className='flex flex-wrap items-center gap-3'>
              <Button
                type='button'
                variant='outline'
                size='sm'
                onClick={() => tiers.append(EMPTY_TOPUP_PROMOTION_TIER)}
              >
                <Plus />
                {t('Add tier')}
              </Button>
              {topTier ? (
                <span className='text-muted-foreground text-sm'>
                  {t(
                    'Topping up {{amount}} in all receives {{bonus}} extra.',
                    topTier
                  )}
                </span>
              ) : null}
            </div>
          </div>
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
