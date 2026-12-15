import { useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  DatePicker,
  Descriptions,
  Drawer,
  Flex,
  Form,
  InputNumber,
  Select,
  Skeleton,
  Space,
  Tag,
  Typography,
} from 'antd';
import dayjs from 'dayjs';
import type { Dayjs } from 'dayjs';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { TokenGatewaySettings, UpstreamToken } from '@/api/types';
import { DASH, formatDateTime, formatRate, formatUsdValue } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { rateSourceValue, rateWindow, tokenUpstreamBound } from './management-display';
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

// FR-UP-031/032: the billing drawer explains the evidence behind routing: upstream
// snapshot status/quota/group rate, snapshot rate, inspected effective rate, the
// windowRate + its source, and an on-demand "inspect now" action. Manual settings always
// win (PUT /gateway forces billingSource=manual) and the form says so in place.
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
      width={780}
      title={t('token.billing.title', { name: token?.name ?? '' })}
      onClose={onClose}
      destroyOnHidden
    >
      {tokenId === 0 || token === null ? null : gatewayQuery.isLoading && !gatewayQuery.data ? (
        <Skeleton active paragraph={{ rows: 8 }} />
      ) : gatewayQuery.isError && !gatewayQuery.data ? (
        <ErrorAlert error={gatewayQuery.error} onRetry={() => gatewayQuery.refetch()} />
      ) : gatewayQuery.data ? (
        <BillingBody key={tokenId} token={token} settings={gatewayQuery.data} />
      ) : null}
    </Drawer>
  );
}

interface BillingBodyProps {
  token: UpstreamToken;
  settings: TokenGatewaySettings;
}

function toFormValues(settings: TokenGatewaySettings): BillingFormValues {
  return {
    billingMode: settings.billingMode || 'unknown',
    billingValidUntil: settings.billingValidUntil ? dayjs(settings.billingValidUntil) : null,
    concurrency: settings.concurrency,
    rpmLimit: settings.rpmLimit,
    manualRate: settings.manualRate ?? null,
  };
}

function BillingBody({ token, settings }: BillingBodyProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<BillingFormValues>();
  const tokenId = token.id;
  const [upstreamId, setUpstreamId] = useState<number | null>(
    token.upstreamId && token.upstreamId > 0 ? token.upstreamId : null,
  );
  const [inspectResult, setInspectResult] = useState<TokenGatewaySettings | null>(null);

  const saveMutation = useMutation({
    mutationFn: (input: TokenGatewaySettings) => api.updateTokenGateway(tokenId, input),
    onSuccess: (updated) => {
      queryClient.setQueryData(upstreamQueryKeys.tokenGateway(tokenId), updated);
      form.setFieldsValue(toFormValues(updated));
      setInspectResult(null);
      message.success(t('common:message.saved'));
      queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
      queryClient.invalidateQueries({ queryKey: ['key-sources'] });
    },
  });

  const inspectMutation = useMutation({
    mutationFn: (id: number) => api.inspectTokenBilling(tokenId, id),
    onSuccess: (merged) => {
      setInspectResult(merged);
      queryClient.setQueryData(upstreamQueryKeys.tokenGateway(tokenId), merged);
      form.setFieldsValue(toFormValues(merged));
      queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
      queryClient.invalidateQueries({ queryKey: ['key-sources'] });
    },
  });

  const handleFinish = (values: BillingFormValues) => {
    const input: TokenGatewaySettings = {
      billingMode: values.billingMode,
      concurrency: values.concurrency,
      rpmLimit: values.rpmLimit,
      billingValidUntil: values.billingValidUntil ? values.billingValidUntil.toISOString() : undefined,
      manualRate: values.manualRate ?? undefined,
    };
    saveMutation.mutate(input);
  };

  const windowView = rateWindow(settings);
  const sourceLabel = enumLabel('rateSource', rateSourceValue(windowView.source));
  const billingSourceLabel = settings.billingSource
    ? enumLabel('billingSource', settings.billingSource)
    : DASH;
  const validUntilLabel = settings.billingValidUntil
    ? t('token.billing.currentValidUntil', {
        value: formatDateTime(settings.billingValidUntil, locale, timeZone),
      })
    : t('token.billing.noValidUntil');
  const bound = tokenUpstreamBound(token);
  const quotaText = t('token.table.quotaValue', {
    quota: formatUsdValue(token.quota, locale),
    used: formatUsdValue(token.quotaUsed, locale),
  });
  const groupText = token.groupName
    ? token.groupName
    : token.groupId !== null && token.groupId !== undefined
      ? `#${token.groupId}`
      : DASH;

  const rateEntries = windowView.entries.map((entry) => {
    const label =
      entry.source === 'log'
        ? t('token.billing.rateWindow.log')
        : entry.source === 'manual'
          ? t('token.billing.rateWindow.manual')
          : entry.source === 'snapshot'
            ? t('token.billing.rateWindow.snapshot')
            : t('token.billing.rateWindow.effective');
    const value = formatRate(entry.rate, locale);
    const at =
      entry.source === 'log' && entry.at
        ? t('token.billing.rateWindow.logAt', {
            value: formatDateTime(entry.at, locale, timeZone),
          })
        : '';
    return {
      key: entry.source,
      label,
      children: (
        <Space size={6} wrap>
          <Typography.Text strong={entry.active}>{value}</Typography.Text>
          {entry.active ? <Tag color="processing">{t('token.billing.rateWindow.active')}</Tag> : null}
          {at ? <Typography.Text type="secondary">{at}</Typography.Text> : null}
        </Space>
      ),
    };
  });

  return (
    <Flex vertical gap="middle">
      <Alert type="info" showIcon message={t('token.billing.routingRule')} />

      <Card size="small" title={t('token.billing.upstreamTitle')}>
        <Descriptions
          size="small"
          column={{ xs: 1, sm: 2, md: 3 }}
          items={[
            {
              key: 'upstreamId',
              label: t('token.table.upstreamId'),
              children: bound ? `#${token.upstreamId}` : t('token.table.unbound'),
            },
            {
              key: 'upstreamStatus',
              label: t('token.table.upstreamStatus'),
              children: token.upstreamStatus ? (
                <Tag color={token.upstreamStatus === 'active' ? 'success' : 'default'}>
                  {enumLabel('upstreamStatus', token.upstreamStatus)}
                </Tag>
              ) : (
                DASH
              ),
            },
            {
              key: 'quota',
              label: t('token.table.quota'),
              children:
                token.quota === null || token.quota === undefined
                  ? token.quotaUsed === null || token.quotaUsed === undefined
                    ? DASH
                    : t('token.table.quotaUsedOnly', {
                        used: formatUsdValue(token.quotaUsed, locale),
                      })
                  : quotaText,
            },
            {
              key: 'expiresAt',
              label: t('token.table.expiresAt'),
              children: formatDateTime(token.upstreamExpiresAt, locale, timeZone),
            },
            {
              key: 'syncedAt',
              label: t('token.billing.upstreamSyncedAt'),
              children: formatDateTime(token.upstreamSyncedAt, locale, timeZone),
            },
            {
              key: 'group',
              label: t('token.table.group'),
              children: groupText,
            },
            {
              key: 'groupRate',
              label: t('token.billing.groupRate'),
              children: formatRate(token.groupRate, locale),
            },
            {
              key: 'snapshotRate',
              label: t('token.billing.snapshotRate'),
              children: formatRate(settings.snapshotRate, locale),
            },
            {
              key: 'effectiveRate',
              label: t('token.billing.effectiveRate'),
              children: formatRate(settings.effectiveRate, locale),
            },
            {
              key: 'manualRate',
              label: t('token.billing.manualRate'),
              children: formatRate(settings.manualRate, locale),
            },
          ]}
        />
      </Card>

      <Card size="small" title={t('token.billing.rateWindow.title')}>
        <Flex vertical gap="small">
          <Typography.Text type="secondary">{t('token.billing.rateWindow.rule')}</Typography.Text>
          <Descriptions
            size="small"
            column={{ xs: 1, sm: 2 }}
            items={[
              {
                key: 'current',
                label: t('token.billing.rateWindow.current'),
                children: (
                  <Space size={6} wrap>
                    <Typography.Text strong>{formatRate(windowView.rate, locale)}</Typography.Text>
                    <Tag>{sourceLabel}</Tag>
                  </Space>
                ),
              },
              ...rateEntries,
            ]}
          />
        </Flex>
      </Card>

      <Card size="small" title={t('token.billing.inspect.title')}>
        <Flex vertical gap="small">
          <Typography.Text type="secondary">{t('token.billing.inspect.notice')}</Typography.Text>
          {bound ? null : (
            <Typography.Text type="secondary">{t('token.billing.inspect.unboundHint')}</Typography.Text>
          )}
          <Space wrap align="center">
            <InputNumber
              min={1}
              precision={0}
              value={upstreamId}
              onChange={(value) => setUpstreamId(typeof value === 'number' ? value : null)}
              placeholder={t('token.billing.inspect.upstreamIdPlaceholder')}
              aria-label={t('token.billing.inspect.upstreamId')}
              addonBefore={t('token.billing.inspect.upstreamId')}
            />
            <Button
              onClick={() => {
                if (upstreamId === null || upstreamId <= 0 || inspectMutation.isPending) return;
                inspectMutation.mutate(upstreamId);
              }}
              loading={inspectMutation.isPending}
              disabled={upstreamId === null || upstreamId <= 0 || inspectMutation.isPending}
            >
              {t('token.billing.inspect.action')}
            </Button>
          </Space>
          {inspectMutation.error ? (
            <ErrorAlert error={inspectMutation.error} title={t('token.billing.inspect.failed')} />
          ) : null}
          {inspectResult ? (
            <Alert
              type="success"
              showIcon
              message={t('token.billing.inspect.success', {
                rate: formatRate(inspectResult.effectiveRate, locale),
                mode: enumLabel('billingMode', inspectResult.billingMode),
                source: enumLabel('billingSource', inspectResult.billingSource || 'unknown'),
              })}
            />
          ) : null}
        </Flex>
      </Card>

      <Form<BillingFormValues>
        form={form}
        layout="vertical"
        initialValues={toFormValues(settings)}
        onFinish={handleFinish}
      >
        <Flex vertical gap="small">
          <Alert type="warning" showIcon message={t('token.billing.manualPriority')} />
          <Typography.Text type="secondary">{t('token.billing.rateRule')}</Typography.Text>
          <Descriptions
            size="small"
            column={{ xs: 1, sm: 2 }}
            items={[
              {
                key: 'billingSource',
                label: t('token.billing.billingSource'),
                children: billingSourceLabel,
              },
              {
                key: 'validUntil',
                label: t('token.billing.validUntil'),
                children: validUntilLabel,
              },
            ]}
          />
          {saveMutation.error ? (
            <ErrorAlert error={saveMutation.error} title={t('common:message.operationFailed')} />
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
              </Space>
            }
          >
            <DatePicker showTime allowClear placeholder={t('token.billing.validUntilPlaceholder')} />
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
              {t('token.billing.saveManual')}
            </Button>
          </Form.Item>
        </Flex>
      </Form>
    </Flex>
  );
}
