import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Empty,
  Flex,
  Form,
  InputNumber,
  Select,
  Skeleton,
  Typography,
} from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { GatewaySettings } from '@/api/types';
import { errorText } from '@/lib/errors';
import { SettingsErrorAlert } from './SettingsErrorAlert';

interface GatewayFormValues {
  gatePolicy: string;
  capabilitySoftTtl: number;
}

// FR-UI-020: M0 exposes exactly two writable gateway fields; retention env values are not returned.
export function GatewaySettingsCard() {
  const { t } = useTranslation(['settings', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<GatewayFormValues>();
  const [saveError, setSaveError] = useState<string | null>(null);

  const gatewayQuery = useQuery({
    queryKey: ['settings', 'gateway'],
    queryFn: api.gatewaySettings,
  });

  useEffect(() => {
    if (!gatewayQuery.data) return;
    form.setFieldsValue({
      gatePolicy: gatewayQuery.data.gatePolicy,
      capabilitySoftTtl: gatewayQuery.data.capabilitySoftTtl,
    });
  }, [form, gatewayQuery.data]);

  const save = useMutation<GatewaySettings, unknown, GatewayFormValues>({
    mutationFn: (input) => api.updateGatewaySettings(input),
    onSuccess: (data) => {
      setSaveError(null);
      form.setFieldsValue({
        gatePolicy: data.gatePolicy,
        capabilitySoftTtl: data.capabilitySoftTtl,
      });
      void message.success(t('gateway.saveSuccess'));
      void queryClient.invalidateQueries({ queryKey: ['settings', 'gateway'] });
    },
    onError: (error) => {
      // FR-I18N-006: 409/4xx responses are mapped through errorText(), never raw server prose.
      setSaveError(errorText(error));
    },
  });

  const submit = (values: GatewayFormValues) => {
    setSaveError(null);
    save.mutate(values);
  };

  const pending = save.isPending;

  return (
    <Card title={t('gateway.title')}>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('gateway.description')}</Typography.Text>
        <Alert
          type="info"
          showIcon
          message={t('gateway.scopeNoteTitle')}
          description={t('gateway.scopeNote')}
        />
        {gatewayQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 4 }} />
        ) : gatewayQuery.isError && !gatewayQuery.data ? (
          <SettingsErrorAlert
            error={gatewayQuery.error}
            onRetry={() => void gatewayQuery.refetch()}
            retrying={gatewayQuery.isFetching}
          />
        ) : gatewayQuery.data ? (
          <Form<GatewayFormValues>
            form={form}
            layout="vertical"
            disabled={pending}
            onFinish={submit}
          >
            <Form.Item
              label={t('gateway.gatePolicy')}
              name="gatePolicy"
              rules={[{ required: true, message: t('common:validation.required') }]}
            >
              <Select
                options={[
                  { value: 'balanced', label: t('gateway.gatePolicyBalanced') },
                  { value: 'strict', label: t('gateway.gatePolicyStrict') },
                ]}
              />
            </Form.Item>
            <Form.Item
              label={t('gateway.capabilitySoftTtl')}
              name="capabilitySoftTtl"
              extra={t('gateway.capabilitySoftTtlHelp')}
              rules={[
                { required: true, message: t('common:validation.required') },
                {
                  type: 'integer',
                  min: 60,
                  max: 86400,
                  message: t('common:validation.range', { min: 60, max: 86400 }),
                },
              ]}
            >
              <InputNumber
                min={60}
                max={86400}
                precision={0}
                step={1}
                addonAfter={t('common:unit.seconds')}
              />
            </Form.Item>
            {saveError ? (
              <Form.Item>
                <Alert
                  type="error"
                  showIcon
                  message={t('gateway.saveFailed')}
                  description={saveError}
                />
              </Form.Item>
            ) : null}
            <Form.Item>
              <Button type="primary" htmlType="submit" loading={pending} disabled={pending}>
                {t('gateway.save')}
              </Button>
            </Form.Item>
          </Form>
        ) : (
          <Empty description={t('common:state.emptyTitle')} />
        )}
      </Flex>
    </Card>
  );
}
