import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Empty,
  Flex,
  Form,
  InputNumber,
  Skeleton,
  Switch,
} from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ProbeSettings } from '@/api/types';
import { errorText } from '@/lib/errors';
import { SettingsCard } from './SettingsCard';
import { SettingsErrorAlert } from './SettingsErrorAlert';

export const PROBE_SETTINGS_QUERY_KEY = ['settings', 'probe'] as const;

type ProbeFormValues = ProbeSettings;
type NumericProbeField = Exclude<keyof ProbeSettings, 'firstEnabled'>;

interface NumberFieldSpec {
  name: NumericProbeField;
  label: string;
  help: string;
  unit: string;
  min: number;
  max: number;
}

// FR-POOL-038/039: global probe strategy. Active probing keeps only the traffic delay
// window; the first-probe queue owns its own cadence, budget, lease and evidence lifetime.
export function ProbeSettingsCard() {
  const { t } = useTranslation(['settings', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<ProbeFormValues>();
  const [saveError, setSaveError] = useState<string | null>(null);

  const probeQuery = useQuery({
    queryKey: PROBE_SETTINGS_QUERY_KEY,
    queryFn: api.probeSettings,
  });

  useEffect(() => {
    if (!probeQuery.data) return;
    form.setFieldsValue(probeQuery.data);
  }, [form, probeQuery.data]);

  const save = useMutation<ProbeSettings, unknown, ProbeFormValues>({
    mutationFn: (input) => api.updateProbeSettings(input),
    onSuccess: (data) => {
      setSaveError(null);
      form.setFieldsValue(data);
      void message.success(t('probe.saveSuccess'));
      void queryClient.invalidateQueries({ queryKey: PROBE_SETTINGS_QUERY_KEY });
    },
    onError: (error) => {
      // FR-I18N-006: 400 invalid_probe_settings is mapped through errorText(), never raw server prose.
      setSaveError(errorText(error));
    },
  });

  const submit = (values: ProbeFormValues) => {
    setSaveError(null);
    save.mutate(values);
  };

  const pending = save.isPending;

  const activeFields: NumberFieldSpec[] = [
    {
      name: 'trafficDelayMinutes',
      label: t('probe.fields.trafficDelayMinutes.label'),
      help: t('probe.fields.trafficDelayMinutes.help'),
      unit: t('probe.unit.minutes'),
      min: 0,
      max: 1440,
    },
  ];

  const firstFields: NumberFieldSpec[] = [
    {
      name: 'firstIntervalSeconds',
      label: t('probe.fields.firstIntervalSeconds.label'),
      help: t('probe.fields.firstIntervalSeconds.help'),
      unit: t('probe.unit.seconds'),
      min: 1,
      max: 60,
    },
    {
      name: 'firstConcurrency',
      label: t('probe.fields.firstConcurrency.label'),
      help: t('probe.fields.firstConcurrency.help'),
      unit: t('probe.unit.concurrency'),
      min: 1,
      max: 8,
    },
    {
      name: 'firstTimeoutSeconds',
      label: t('probe.fields.firstTimeoutSeconds.label'),
      help: t('probe.fields.firstTimeoutSeconds.help'),
      unit: t('probe.unit.seconds'),
      min: 5,
      max: 120,
    },
    {
      name: 'firstSiteRatePerMinute',
      label: t('probe.fields.firstSiteRatePerMinute.label'),
      help: t('probe.fields.firstSiteRatePerMinute.help'),
      unit: t('probe.unit.times'),
      min: 1,
      max: 60,
    },
    {
      name: 'firstSiteRatePerHour',
      label: t('probe.fields.firstSiteRatePerHour.label'),
      help: t('probe.fields.firstSiteRatePerHour.help'),
      unit: t('probe.unit.times'),
      min: 1,
      max: 1000,
    },
    {
      name: 'firstKeyDailyLimit',
      label: t('probe.fields.firstKeyDailyLimit.label'),
      help: t('probe.fields.firstKeyDailyLimit.help'),
      unit: t('probe.unit.times'),
      min: 0,
      max: 100000,
    },
    {
      name: 'firstQueueTtlHours',
      label: t('probe.fields.firstQueueTtlHours.label'),
      help: t('probe.fields.firstQueueTtlHours.help'),
      unit: t('probe.unit.hours'),
      min: 1,
      max: 168,
    },
    {
      name: 'firstMaxAttempts',
      label: t('probe.fields.firstMaxAttempts.label'),
      help: t('probe.fields.firstMaxAttempts.help'),
      unit: t('probe.unit.times'),
      min: 1,
      max: 10,
    },
    {
      name: 'firstRetryDelayMinutes',
      label: t('probe.fields.firstRetryDelayMinutes.label'),
      help: t('probe.fields.firstRetryDelayMinutes.help'),
      unit: t('probe.unit.minutes'),
      min: 1,
      max: 1440,
    },
    {
      name: 'firstMaxOutputTokens',
      label: t('probe.fields.firstMaxOutputTokens.label'),
      help: t('probe.fields.firstMaxOutputTokens.help'),
      unit: t('probe.unit.tokens'),
      min: 8,
      max: 256,
    },
    {
      name: 'firstValidityHours',
      label: t('probe.fields.firstValidityHours.label'),
      help: t('probe.fields.firstValidityHours.help'),
      unit: t('probe.unit.hours'),
      min: 1,
      max: 720,
    },
  ];

  const renderNumberField = (field: NumberFieldSpec) => {
    const hourlyField = field.name === 'firstSiteRatePerHour';
    return (
      <Form.Item
        key={field.name}
        label={field.label}
        name={field.name}
        extra={field.help}
        dependencies={hourlyField ? ['firstSiteRatePerMinute'] : undefined}
        rules={[
          { required: true, message: t('common:validation.required') },
          {
            type: 'integer',
            min: field.min,
            max: field.max,
            message: t('common:validation.range', { min: field.min, max: field.max }),
          },
          ...(hourlyField
            ? [
                {
                  validator: async (_rule: unknown, value: number | undefined) => {
                    const perMinute = form.getFieldValue('firstSiteRatePerMinute') as number | undefined;
                    if (typeof value !== 'number' || typeof perMinute !== 'number') return;
                    if (value < perMinute) throw new Error(t('probe.hourlyBelowMinute'));
                  },
                },
              ]
            : []),
        ]}
      >
        <InputNumber
          min={field.min}
          max={field.max}
          precision={0}
          step={1}
          addonAfter={field.unit}
        />
      </Form.Item>
    );
  };

  return (
    <Flex vertical gap="small">
      {probeQuery.isLoading ? (
        <SettingsCard title={t('probe.active.title')}>
          <Skeleton active paragraph={{ rows: 6 }} />
        </SettingsCard>
      ) : probeQuery.isError && !probeQuery.data ? (
        <SettingsErrorAlert
          error={probeQuery.error}
          onRetry={() => void probeQuery.refetch()}
          retrying={probeQuery.isFetching}
        />
      ) : probeQuery.data ? (
        <Form<ProbeFormValues>
          form={form}
          layout="vertical"
          disabled={pending}
          onFinish={submit}
        >
          <Flex vertical gap="small">
            <SettingsCard
              title={t('probe.active.title')}
              description={t('probe.active.description')}
            >
              <Flex vertical gap="small">
                {activeFields.map(renderNumberField)}
              </Flex>
            </SettingsCard>
            <SettingsCard
              title={t('probe.first.title')}
              description={t('probe.first.description')}
            >
              <Flex vertical gap="small">
                <Form.Item
                  label={t('probe.fields.firstEnabled.label')}
                  name="firstEnabled"
                  valuePropName="checked"
                  extra={t('probe.fields.firstEnabled.help')}
                >
                  <Switch />
                </Form.Item>
                {firstFields.map(renderNumberField)}
                {saveError ? (
                  <Alert
                    type="error"
                    showIcon
                    message={t('probe.saveFailed')}
                    description={saveError}
                  />
                ) : null}
                <Form.Item>
                  <Button type="primary" htmlType="submit" loading={pending} disabled={pending}>
                    {t('probe.save')}
                  </Button>
                </Form.Item>
              </Flex>
            </SettingsCard>
          </Flex>
        </Form>
      ) : (
        <SettingsCard title={t('probe.first.title')}>
          <Empty description={t('common:state.emptyTitle')} />
        </SettingsCard>
      )}
    </Flex>
  );
}
