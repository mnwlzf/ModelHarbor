import { Alert, App, Button, DatePicker, Drawer, Form, InputNumber, Select, Skeleton, Space, Typography } from 'antd';
import dayjs from 'dayjs';
import type { Dayjs } from 'dayjs';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { TokenGatewaySettings, UpstreamToken } from '@/api/types';
import { formatDateTime } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { ErrorAlert, upstreamLocale, upstreamQueryKeys } from './shared';

interface BillingFormValues {
  billingMode: string;
  billingValidUntil: Dayjs | null;
  concurrency: number;
  rpmLimit: number;
  manualRate: number | null;
}

interface TokenBillingDrawerProps {
  token: UpstreamToken | null;
  onClose: () => void;
}

// FR-UP-031 / FR-POOL-002: the routing contract is stated in place. manualRate
// is the only M0 rate evidence and an empty field is unknown, never zero.
export function TokenBillingDrawer({ token, onClose }: TokenBillingDrawerProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const tokenId = token?.id ?? 0;

  const gatewayQuery = useQuery({
    queryKey: upstreamQueryKeys.tokenGateway(tokenId),
    queryFn: () => api.tokenGateway(tokenId),
    enabled: tokenId > 0,
  });

  return (
    <Drawer
      open={tokenId > 0}
      width={640}
      title={t('token.billing.title', { name: token?.name ?? '' })}
      onClose={onClose}
    >
      {tokenId === 0 ? null : gatewayQuery.isLoading ? (
        <Skeleton active />
      ) : gatewayQuery.isError && !gatewayQuery.data ? (
        <ErrorAlert error={gatewayQuery.error} onRetry={() => gatewayQuery.refetch()} />
      ) : gatewayQuery.data ? (
        <BillingForm tokenId={tokenId} settings={gatewayQuery.data} />
      ) : null}
    </Drawer>
  );
}

interface BillingFormProps {
  tokenId: number;
  settings: TokenGatewaySettings;
}

function BillingForm({ tokenId, settings }: BillingFormProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<BillingFormValues>();

  const saveMutation = useMutation({
    mutationFn: (input: TokenGatewaySettings) => api.updateTokenGateway(tokenId, input),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.tokenGateway(tokenId) });
      message.success(t('common:message.saved'));
    },
  });

  const handleFinish = async (values: BillingFormValues) => {
    const input: TokenGatewaySettings = {
      billingMode: values.billingMode,
      concurrency: values.concurrency,
      rpmLimit: values.rpmLimit,
      billingValidUntil: values.billingValidUntil ? values.billingValidUntil.toISOString() : undefined,
      manualRate: values.manualRate ?? undefined,
    };
    try {
      await saveMutation.mutateAsync(input);
    } catch {
      // The inline alert renders the localised reason and request ID.
    }
  };

  const validUntilLabel = settings.billingValidUntil
    ? t('token.billing.currentValidUntil', {
        value: formatDateTime(settings.billingValidUntil, locale, timeZone),
      })
    : t('token.billing.noValidUntil');

  return (
    <Form<BillingFormValues>
      form={form}
      layout="vertical"
      initialValues={{
        billingMode: settings.billingMode || 'unknown',
        billingValidUntil: settings.billingValidUntil ? dayjs(settings.billingValidUntil) : null,
        concurrency: settings.concurrency,
        rpmLimit: settings.rpmLimit,
        manualRate: settings.manualRate ?? null,
      }}
      onFinish={handleFinish}
    >
      <Form.Item>
        <Alert type="warning" showIcon message={t('token.billing.routingRule')} />
      </Form.Item>
      <Form.Item>
        <Alert type="info" showIcon message={t('token.billing.rateRule')} />
      </Form.Item>
      {saveMutation.error ? (
        <Form.Item>
          <ErrorAlert error={saveMutation.error} title={t('common:message.operationFailed')} />
        </Form.Item>
      ) : null}
      <Form.Item
        label={t('token.billing.modeLabel')}
        name="billingMode"
        rules={[{ required: true, message: t('common:validation.required') }]}
      >
        <Select
          options={['balance', 'subscription', 'unknown'].map((value) => ({
            value,
            label: enumLabel('billingMode', value),
          }))}
        />
      </Form.Item>
      <Form.Item
        label={t('token.billing.validUntil')}
        name="billingValidUntil"
        extra={
          <Space direction="vertical" size={2}>
            <Typography.Text type="secondary">{t('token.billing.validUntilHint')}</Typography.Text>
            <Typography.Text type="secondary">{validUntilLabel}</Typography.Text>
          </Space>
        }
      >
        <DatePicker
          showTime
          allowClear
          placeholder={t('token.billing.validUntilPlaceholder')}
        />
      </Form.Item>
      <Form.Item
        label={t('token.billing.concurrency')}
        name="concurrency"
        extra={t('token.billing.concurrencyHint')}
        rules={[{ required: true, message: t('common:validation.number') }]}
      >
        <InputNumber min={0} step={1} precision={0} />
      </Form.Item>
      <Form.Item
        label={t('token.billing.rpmLimit')}
        name="rpmLimit"
        extra={t('token.billing.rpmLimitHint')}
        rules={[{ required: true, message: t('common:validation.number') }]}
      >
        <InputNumber min={0} step={1} precision={0} />
      </Form.Item>
      <Form.Item
        label={t('token.billing.manualRate')}
        name="manualRate"
        extra={t('token.billing.manualRateHint')}
      >
        <InputNumber min={0} step={0.01} placeholder={t('token.billing.manualRatePlaceholder')} />
      </Form.Item>
      <Form.Item>
        <Button
          type="primary"
          htmlType="submit"
          loading={saveMutation.isPending}
          disabled={saveMutation.isPending}
        >
          {t('common:action.save')}
        </Button>
      </Form.Item>
    </Form>
  );
}
