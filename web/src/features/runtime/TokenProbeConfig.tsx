import { useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  Col,
  Descriptions,
  Divider,
  Flex,
  Form,
  InputNumber,
  Row,
  Select,
  Space,
  Switch,
  Tag,
  Typography,
} from 'antd';
import { api } from '@/api/endpoints';
import { ApiError } from '@/api/client';
import type { ModelPoolConfig, TokenModelPool } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { EmptyGuidance, ErrorCodeValue, ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { parsePositiveInt, useFormatLocale } from './runtimeFormat';
import type { TokenOption } from './types';

// FR-UI-019 / FR-POOL-033: token probe configuration and the explicit probe reset.
const PROTOCOLS = ['chat', 'messages', 'responses', 'gemini'] as const;
const STRATEGIES = [
  'priority',
  'round_robin',
  'fair_share',
  'cost_first',
  'stable_first',
  'balanced',
] as const;

interface ProbeConfigFormValues {
  enabled: boolean;
  autoProbe: boolean;
  probeProfile: string;
  probeReasoning: boolean;
  probeContinuation: boolean;
  probeClientProtocols: string[];
  refreshMinutes: number | null;
  probeDailyLimit: number | null;
  probeValidityHours: number | null;
  probeRatePerMinute: number | null;
  discoveryDailyLimit: number | null;
  revalidateBeforeHours: number | null;
  trafficFreshMinutes: number | null;
  protocols: string[];
  strategy?: string;
}

function toFormValues(config: ModelPoolConfig): ProbeConfigFormValues {
  return {
    enabled: config.enabled,
    autoProbe: config.autoProbe,
    probeProfile: config.probeProfile || 'basic',
    probeReasoning: config.probeReasoning,
    probeContinuation: config.probeContinuation,
    probeClientProtocols: config.probeClientProtocols ?? [],
    refreshMinutes: config.refreshMinutes ?? 0,
    probeDailyLimit: config.probeDailyLimit ?? 0,
    probeValidityHours: config.probeValidityHours ?? 0,
    probeRatePerMinute: config.probeRatePerMinute ?? 0,
    discoveryDailyLimit: config.discoveryDailyLimit ?? 0,
    revalidateBeforeHours: config.revalidateBeforeHours ?? 0,
    trafficFreshMinutes: config.trafficFreshMinutes ?? 0,
    protocols: config.protocols ?? [],
    strategy: config.strategy || undefined,
  };
}

function toConfig(values: ProbeConfigFormValues): ModelPoolConfig {
  const config: ModelPoolConfig = {
    enabled: values.enabled,
    autoProbe: values.autoProbe,
    probeProfile: values.probeProfile,
    probeReasoning: values.probeReasoning,
    probeContinuation: values.probeContinuation,
    probeClientProtocols: values.probeClientProtocols ?? [],
    refreshMinutes: values.refreshMinutes ?? 0,
    probeDailyLimit: values.probeDailyLimit ?? 0,
    probeValidityHours: values.probeValidityHours ?? 0,
    probeRatePerMinute: values.probeRatePerMinute ?? 0,
    discoveryDailyLimit: values.discoveryDailyLimit ?? 0,
    revalidateBeforeHours: values.revalidateBeforeHours ?? 0,
    trafficFreshMinutes: values.trafficFreshMinutes ?? 0,
    protocols: values.protocols ?? [],
  };
  if (values.strategy) config.strategy = values.strategy;
  return config;
}

function isPoolVersionConflict(error: unknown): boolean {
  return error instanceof ApiError && error.code === 'pool_version_conflict';
}

interface SaveVariables {
  tokenId: number;
  version: number;
  config: ModelPoolConfig;
}

interface TokenProbeConfigProps {
  tokens: TokenOption[];
  tokensLoading: boolean;
  tokensError: unknown;
  onRetryTokens: () => void;
}

export function TokenProbeConfig({
  tokens,
  tokensLoading,
  tokensError,
  onRetryTokens,
}: TokenProbeConfigProps) {
  const { t, i18n } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const { message, modal } = App.useApp();
  const [searchParams, setSearchParams] = useSearchParams();
  const [form] = Form.useForm<ProbeConfigFormValues>();
  const [saveError, setSaveError] = useState<unknown>(null);
  const [resetError, setResetError] = useState<unknown>(null);
  const loadedKeyRef = useRef('');

  const rawToken = searchParams.get('token');
  const tokenId = parsePositiveInt(rawToken);
  const tokenIdInvalid = rawToken !== null && rawToken !== '' && tokenId === null;
  const tokenKnown = tokenId !== null && tokens.some((token) => token.value === tokenId);

  const setTokenParam = (value: number | null) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        if (value === null) next.delete('token');
        else next.set('token', String(value));
        return next;
      },
      { replace: true },
    );
  };

  useEffect(() => {
    setSaveError(null);
    setResetError(null);
  }, [tokenId]);

  const poolQuery = useQuery({
    queryKey: ['token-model-pool', tokenId],
    queryFn: () => api.tokenModelPool(tokenId as number),
    enabled: tokenKnown,
  });

  const pool = poolQuery.data;

  useEffect(() => {
    if (!pool) {
      loadedKeyRef.current = '';
      return;
    }
    const key = `${pool.tokenId}:${pool.version}`;
    if (loadedKeyRef.current === key) return;
    loadedKeyRef.current = key;
    form.setFieldsValue(toFormValues(pool.config));
  }, [pool, form]);

  const saveMutation = useMutation({
    mutationFn: (variables: SaveVariables) =>
      api.updateTokenModelPool(variables.tokenId, {
        version: variables.version,
        ...variables.config,
      }),
    onSuccess: (result) => {
      queryClient.setQueryData<TokenModelPool>(
        ['token-model-pool', result.tokenId],
        (previous) =>
          previous
            ? { ...previous, version: result.version, config: result.config }
            : previous,
      );
      loadedKeyRef.current = `${result.tokenId}:${result.version}`;
      form.setFieldsValue(toFormValues(result.config));
      setSaveError(null);
      message.success(t('runtime:config.saved'));
    },
    onError: (error) => {
      setSaveError(error);
    },
  });

  const resetMutation = useMutation({
    mutationFn: (id: number) => api.resetProbe(id),
    onSuccess: (result) => {
      setResetError(null);
      message.success(
        t('runtime:config.resetSuccess', {
          count: formatNumber(result.targets, locale),
        }),
      );
      void queryClient.invalidateQueries({ queryKey: ['token-model-pool', result.tokenId] });
      void queryClient.invalidateQueries({ queryKey: ['probe-flow'] });
    },
    onError: (error) => {
      setResetError(error);
    },
  });

  const protocolOptions = useMemo(
    () => PROTOCOLS.map((protocol) => ({ value: protocol, label: enumLabel('protocol', protocol) })),
    [t, i18n.language],
  );
  const strategyOptions = useMemo(
    () => STRATEGIES.map((strategy) => ({ value: strategy, label: enumLabel('strategy', strategy) })),
    [t, i18n.language],
  );
  const profileOptions = useMemo(
    () => [
      { value: 'basic', label: t('runtime:config.profile.basic') },
      { value: 'coding', label: t('runtime:config.profile.coding') },
    ],
    [t, i18n.language],
  );

  const validateRangeOrZero =
    (min: number, max: number) =>
    (_: unknown, value: number | null | undefined) => {
      if (value === null || value === undefined) return Promise.resolve();
      if (value === 0 || (Number.isInteger(value) && value >= min && value <= max)) {
        return Promise.resolve();
      }
      return Promise.reject(
        new Error(t('runtime:config.validation.rangeOrZero', { min, max })),
      );
    };

  const validateIntegerInRange =
    (min: number, max: number) =>
    (_: unknown, value: number | null | undefined) => {
      if (value === null || value === undefined) return Promise.resolve();
      if (Number.isInteger(value) && value >= min && value <= max) return Promise.resolve();
      return Promise.reject(
        new Error(t('runtime:config.validation.rangeInteger', { min, max })),
      );
    };

  const validateNonNegativeInteger = (_: unknown, value: number | null | undefined) => {
    if (value === null || value === undefined) return Promise.resolve();
    if (Number.isInteger(value) && value >= 0) return Promise.resolve();
    return Promise.reject(new Error(t('runtime:config.validation.nonNegativeInteger')));
  };

  const handleSave = (values: ProbeConfigFormValues) => {
    if (tokenId === null || !pool) return;
    setSaveError(null);
    saveMutation.mutate({ tokenId, version: pool.version, config: toConfig(values) });
  };

  const reloadConfig = async () => {
    setSaveError(null);
    const result = await poolQuery.refetch();
    if (result.data) {
      loadedKeyRef.current = `${result.data.tokenId}:${result.data.version}`;
      form.setFieldsValue(toFormValues(result.data.config));
      message.success(t('runtime:config.reloaded'));
    }
  };

  const confirmReset = () => {
    if (tokenId === null || !pool) return;
    modal.confirm({
      title: t('runtime:config.resetConfirmTitle'),
      content: t('runtime:config.resetConfirmContent', {
        count: formatNumber(pool.usage.probes, locale),
      }),
      okText: t('runtime:config.resetConfirmOk'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => {
        setResetError(null);
        return resetMutation.mutateAsync(tokenId).catch(() => undefined);
      },
    });
  };

  const busy = saveMutation.isPending || resetMutation.isPending;

  return (
    <Flex vertical gap="middle">
      <Flex vertical gap="small">
        <Typography.Text strong>{t('runtime:config.tokenSelect')}</Typography.Text>
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          loading={tokensLoading}
          disabled={busy}
          options={tokens}
          value={tokenId ?? undefined}
          placeholder={t('runtime:config.tokenPlaceholder')}
          notFoundContent={tokensLoading ? t('common:state.loading') : t('common:table.empty')}
          aria-label={t('runtime:config.tokenSelect')}
          onChange={(value: number | undefined) => setTokenParam(value ?? null)}
        />
      </Flex>

      {tokensError ? (
        <ErrorNotice
          title={t('runtime:config.tokenOptionsErrorTitle')}
          error={tokensError}
          onRetry={onRetryTokens}
          retrying={tokensLoading}
        />
      ) : null}

      {tokensLoading && tokens.length === 0 ? <LoadingBlock rows={3} /> : null}

      {tokenIdInvalid ? (
        <Alert
          type="warning"
          showIcon
          message={t('runtime:config.invalidToken')}
          action={
            <Button size="small" onClick={() => setTokenParam(null)}>
              {t('runtime:config.clearToken')}
            </Button>
          }
        />
      ) : null}

      {!tokensLoading && !tokensError && tokens.length === 0 ? (
        <EmptyGuidance
          title={t('runtime:config.tokensEmptyTitle')}
          description={t('runtime:config.tokensEmptyDescription')}
          action={<Button onClick={() => navigate('/upstream')}>{t('runtime:config.goToUpstream')}</Button>}
        />
      ) : null}

      {!tokensLoading && tokens.length > 0 && tokenId === null && !tokenIdInvalid ? (
        <EmptyGuidance
          title={t('runtime:config.noTokenTitle')}
          description={t('runtime:config.noTokenDescription')}
        />
      ) : null}

      {!tokensLoading && tokens.length > 0 && tokenId !== null && !tokenKnown ? (
        <EmptyGuidance
          title={t('runtime:config.tokenNotFoundTitle')}
          description={t('runtime:config.tokenNotFoundDescription')}
          action={
            <Button onClick={() => setTokenParam(null)}>{t('runtime:config.clearToken')}</Button>
          }
        />
      ) : null}

      {tokenKnown && poolQuery.isLoading ? <LoadingBlock rows={5} /> : null}

      {tokenKnown && poolQuery.isError ? (
        <ErrorNotice
          error={poolQuery.error}
          onRetry={() => {
            void poolQuery.refetch();
          }}
          retrying={poolQuery.isFetching}
        />
      ) : null}

      {tokenKnown && pool ? (
        <Flex vertical gap="middle">
          <Descriptions
            title={t('runtime:config.usageTitle')}
            bordered
            size="small"
            column={{ xs: 1, md: 2 }}
            items={[
              {
                key: 'discovery',
                label: t('runtime:config.discovery'),
                children: t('runtime:config.discoveryValue', {
                  used: formatNumber(pool.usage.discoveryToday, locale),
                  limit: formatNumber(pool.usage.discoveryLimit, locale),
                }),
              },
              {
                key: 'probes',
                label: t('runtime:config.probeUsage'),
                children: t('runtime:config.probeValue', {
                  passed: formatNumber(pool.usage.passed, locale),
                  probes: formatNumber(pool.usage.probes, locale),
                }),
              },
              {
                key: 'lastRefresh',
                label: t('runtime:config.lastRefresh'),
                children: formatDateTime(pool.lastRefresh, locale, timeZone),
              },
              {
                key: 'nextRefresh',
                label: t('runtime:config.nextRefresh'),
                children: formatDateTime(pool.nextRefresh, locale, timeZone),
              },
              {
                key: 'lastError',
                label: t('runtime:config.lastError'),
                children: <ErrorCodeValue code={pool.lastError} />,
              },
            ]}
          />

          <Space wrap align="center">
            <Tag>{t('runtime:config.versionTag', { version: pool.version })}</Tag>
            <Button
              onClick={() => {
                void reloadConfig();
              }}
              loading={poolQuery.isFetching}
              disabled={busy}
            >
              {t('runtime:config.reload')}
            </Button>
            <Button danger onClick={confirmReset} loading={resetMutation.isPending} disabled={busy}>
              {t('runtime:config.reset')}
            </Button>
          </Space>

          {saveError ? (
            <ErrorNotice
              error={saveError}
              title={
                isPoolVersionConflict(saveError)
                  ? t('runtime:config.versionConflictTitle')
                  : t('runtime:config.saveFailedTitle')
              }
              action={
                isPoolVersionConflict(saveError) ? (
                  <Button
                    onClick={() => {
                      void reloadConfig();
                    }}
                    loading={poolQuery.isFetching}
                    disabled={busy}
                  >
                    {t('runtime:config.reload')}
                  </Button>
                ) : undefined
              }
            />
          ) : null}

          {resetError ? (
            <ErrorNotice error={resetError} title={t('runtime:config.resetFailedTitle')} />
          ) : null}

          <Divider />

          <Flex vertical gap="small">
            <Typography.Title level={5}>{t('runtime:config.formTitle')}</Typography.Title>
            <Typography.Text type="secondary">{t('runtime:config.formHint')}</Typography.Text>
          </Flex>

          <Form<ProbeConfigFormValues>
            form={form}
            layout="vertical"
            disabled={busy}
            onFinish={handleSave}
          >
            <Row gutter={[16, 0]}>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.enabled')}
                  name="enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.autoProbe')}
                  name="autoProbe"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeProfile')}
                  name="probeProfile"
                  rules={[{ required: true, message: t('common:validation.required') }]}
                >
                  <Select options={profileOptions} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeReasoning')}
                  name="probeReasoning"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeContinuation')}
                  name="probeContinuation"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeClientProtocols')}
                  name="probeClientProtocols"
                  extra={t('runtime:config.help.probeClientProtocols')}
                >
                  <Select mode="multiple" options={protocolOptions} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.protocols')}
                  name="protocols"
                  extra={t('runtime:config.help.protocols')}
                >
                  <Select mode="multiple" options={protocolOptions} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.refreshMinutes')}
                  name="refreshMinutes"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateRangeOrZero(5, 1440) },
                  ]}
                  extra={t('runtime:config.help.refreshMinutes')}
                >
                  <InputNumber min={0} max={1440} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeDailyLimit')}
                  name="probeDailyLimit"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateNonNegativeInteger },
                  ]}
                  extra={t('runtime:config.help.probeDailyLimit')}
                >
                  <InputNumber min={0} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeValidityHours')}
                  name="probeValidityHours"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateRangeOrZero(1, 168) },
                  ]}
                  extra={t('runtime:config.help.probeValidityHours')}
                >
                  <InputNumber min={0} max={168} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.probeRatePerMinute')}
                  name="probeRatePerMinute"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateRangeOrZero(1, 60) },
                  ]}
                  extra={t('runtime:config.help.probeRatePerMinute')}
                >
                  <InputNumber min={0} max={60} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.discoveryDailyLimit')}
                  name="discoveryDailyLimit"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateRangeOrZero(1, 1000) },
                  ]}
                  extra={t('runtime:config.help.discoveryDailyLimit')}
                >
                  <InputNumber min={0} max={1000} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.revalidateBeforeHours')}
                  name="revalidateBeforeHours"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateNonNegativeInteger },
                  ]}
                  extra={t('runtime:config.help.revalidateBeforeHours')}
                >
                  <InputNumber min={0} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.trafficFreshMinutes')}
                  name="trafficFreshMinutes"
                  rules={[
                    { required: true, message: t('common:validation.required') },
                    { validator: validateIntegerInRange(-1, 1440) },
                  ]}
                  extra={t('runtime:config.help.trafficFreshMinutes')}
                >
                  <InputNumber min={-1} max={1440} step={1} precision={0} changeOnWheel={false} />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item
                  label={t('runtime:config.fields.strategy')}
                  name="strategy"
                  extra={t('runtime:config.help.strategy')}
                >
                  <Select allowClear options={strategyOptions} />
                </Form.Item>
              </Col>
            </Row>
            <Form.Item>
              <Button
                type="primary"
                htmlType="submit"
                loading={saveMutation.isPending}
                disabled={resetMutation.isPending}
              >
                {t('common:action.saveChanges')}
              </Button>
            </Form.Item>
          </Form>
        </Flex>
      ) : null}
    </Flex>
  );
}
