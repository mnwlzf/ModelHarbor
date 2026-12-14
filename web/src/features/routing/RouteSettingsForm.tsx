// FR-RT-003/004/006/009, FR-UI-013: route gateway settings with versioned saves.
import { useMemo, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Flex,
  Form,
  Input,
  InputNumber,
  Row,
  Select,
  Switch,
  Typography,
} from 'antd';
import { ReloadOutlined, SaveOutlined } from '@ant-design/icons';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { ApiError } from '@/api/client';
import { api } from '@/api/endpoints';
import type {
  ChannelGatewaySettings,
  Route,
  RouteGatewayResponse,
  RouteGatewaySettings,
} from '@/api/types';
import { formatNumber, formatMicro, DASH } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { RequestErrorAlert } from './RequestError';
import {
  PROTOCOLS,
  STRATEGIES,
  formatLocale,
  limitedStrategy,
  microInputValue,
  nameOrId,
  parseMicroInput,
  routingKeys,
} from './routing-utils';

interface ChannelFormValues {
  channelId: number;
  protocols: string[];
  weight: number | null;
  inputPriceMicro: string;
  outputPriceMicro: string;
  cacheReadPriceMicro: string;
  cacheWritePriceMicro: string;
}

interface RouteSettingsFormValues {
  strategy: string;
  maxAttempts: number;
  timeoutSeconds: number;
  allowConversion: boolean;
  allowContinuation: boolean;
  maxContextTokens: number | null;
  channels: ChannelFormValues[];
}

interface RouteSettingsFormProps {
  route: Route;
  gateway: RouteGatewayResponse;
  channelSettings: ChannelGatewaySettings[];
  onReload: () => void;
}

export function RouteSettingsForm({
  route,
  gateway,
  channelSettings,
  onReload,
}: RouteSettingsFormProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [form] = Form.useForm<RouteSettingsFormValues>();
  const settings = gateway.settings;

  const initialValues = useMemo<RouteSettingsFormValues>(
    () => ({
      strategy: settings.strategy || route.settings.strategy || route.strategy || 'priority',
      maxAttempts: settings.maxAttempts || 3,
      timeoutSeconds: settings.timeoutSeconds || 300,
      allowConversion: settings.allowConversion ?? false,
      allowContinuation: settings.allowContinuation ?? false,
      maxContextTokens:
        settings.maxContextTokens && settings.maxContextTokens > 0
          ? settings.maxContextTokens
          : null,
      channels: channelSettings.map((channel) => ({
        channelId: channel.channelId ?? 0,
        protocols: channel.protocols ?? [],
        weight: channel.weight && channel.weight > 0 ? channel.weight : null,
        inputPriceMicro: microInputValue(channel.inputPriceMicro),
        outputPriceMicro: microInputValue(channel.outputPriceMicro),
        cacheReadPriceMicro: microInputValue(channel.cacheReadPriceMicro),
        cacheWritePriceMicro: microInputValue(channel.cacheWritePriceMicro),
      })),
    }),
    [channelSettings, route.settings.strategy, route.strategy, settings],
  );

  const strategyOptions = STRATEGIES.map((value) => ({
    value,
    label: limitedStrategy(value)
      ? t('routing:settings.strategyLimitedOption', {
          strategy: enumLabel('strategy', value),
        })
      : enumLabel('strategy', value),
  }));

  const protocolOptions = PROTOCOLS.map((value) => ({
    value,
    label: enumLabel('protocol', value),
  }));

  const mutation = useMutation({
    mutationFn: (values: RouteSettingsFormValues) => {
      const formChannels = values.channels ?? [];
      const formByChannelId = new Map(formChannels.map((channel) => [channel.channelId, channel]));
      const payloadChannels: ChannelGatewaySettings[] = channelSettings.map((channel, index) => {
        const channelId = channel.channelId ?? formChannels[index]?.channelId ?? 0;
        const formChannel = formByChannelId.get(channelId) ?? formChannels[index];
        return {
          ...channel,
          channelId,
          protocols: formChannel?.protocols ?? channel.protocols ?? [],
          weight: formChannel?.weight === null || formChannel?.weight === undefined ? 0 : formChannel.weight,
          inputPriceMicro: parseMicroInput(formChannel?.inputPriceMicro),
          outputPriceMicro: parseMicroInput(formChannel?.outputPriceMicro),
          cacheReadPriceMicro: parseMicroInput(formChannel?.cacheReadPriceMicro),
          cacheWritePriceMicro: parseMicroInput(formChannel?.cacheWritePriceMicro),
        };
      });
      const payload: RouteGatewaySettings = {
        ...settings,
        strategy: values.strategy,
        maxAttempts: values.maxAttempts,
        timeoutSeconds: values.timeoutSeconds,
        allowConversion: values.allowConversion,
        allowContinuation: values.allowContinuation,
        maxContextTokens: values.maxContextTokens ?? 0,
        channels: payloadChannels,
        version: gateway.version,
      };
      return api.updateRouteGateway(route.id, payload);
    },
    onSuccess: async () => {
      setSubmitError(null);
      message.success(t('routing:settings.saved'));
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: routingKeys.gateway(route.id) }),
        queryClient.invalidateQueries({ queryKey: routingKeys.routes() }),
        queryClient.invalidateQueries({ queryKey: routingKeys.preview(route.id) }),
      ]);
    },
    onError: (error) => {
      setSubmitError(error);
    },
  });

  const integerRangeRule = (min: number, max: number, messageText: string) => ({
    validator: async (_rule: unknown, value: unknown) => {
      if (value === null || value === undefined || value === '') return;
      if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < min || value > max) {
        throw new Error(messageText);
      }
    },
  });

  const optionalIntegerRule = (min: number, messageText: string) => ({
    validator: async (_rule: unknown, value: unknown) => {
      if (value === null || value === undefined || value === '') return;
      if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < min) {
        throw new Error(messageText);
      }
    },
  });

  const priceRule = {
    validator: async (_rule: unknown, value: unknown) => {
      if (value === null || value === undefined) return;
      const text = String(value).trim();
      if (text === '') return;
      if (!/^\d+$/.test(text) || !Number.isSafeInteger(Number(text))) {
        throw new Error(t('routing:settings.priceRule'));
      }
    },
  };

  const routeChannels = route.channels ?? [];
  const channelLabel = (channelSetting: ChannelGatewaySettings, index: number) => {
    const channel =
      routeChannels.find((item) => item.id === channelSetting.channelId) ?? routeChannels[index];
    if (!channel) {
      return t('routing:settings.channelTitle', {
        channelId: formatNumber(channelSetting.channelId, locale),
        site: t('routing:settings.channelUnknown'),
        account: t('routing:settings.channelUnknown'),
        token: t('routing:settings.channelUnknown'),
        model: DASH,
      });
    }
    return t('routing:settings.channelTitle', {
      channelId: formatNumber(channel.id, locale),
      site: nameOrId(channel.siteName, channel.siteId),
      account: nameOrId(channel.accountName, channel.accountId),
      token: nameOrId(channel.tokenName, channel.tokenId),
      model: channel.upstreamModel,
    });
  };

  const isConflict = submitError instanceof ApiError && submitError.code === 'route_version_conflict';

  return (
    <Flex vertical gap="middle">
      <Alert
        type="warning"
        showIcon
        message={t('routing:settings.m0LimitsTitle')}
        description={
          <Flex vertical gap={4}>
            <Typography.Text>{t('routing:settings.m0LimitConversion')}</Typography.Text>
            <Typography.Text>{t('routing:settings.m0LimitContinuation')}</Typography.Text>
            <Typography.Text>{t('routing:settings.m0LimitContext')}</Typography.Text>
            <Typography.Text>{t('routing:settings.m0LimitWeight')}</Typography.Text>
          </Flex>
        }
      />

      <Typography.Text type="secondary">
        {t('routing:settings.version', { version: formatNumber(gateway.version, locale) })}
      </Typography.Text>

      {submitError ? (
        <Flex vertical gap="small">
          <RequestErrorAlert
            error={submitError}
            title={t('common:message.operationFailed')}
            action={
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => {
                  setSubmitError(null);
                  onReload();
                }}
              >
                {t('routing:settings.reload')}
              </Button>
            }
          />
          {isConflict ? (
            <Typography.Text type="secondary">
              {t('routing:settings.conflictHint')}
            </Typography.Text>
          ) : null}
        </Flex>
      ) : null}

      <Form<RouteSettingsFormValues>
        form={form}
        layout="vertical"
        initialValues={initialValues}
        onFinish={(values) => {
          setSubmitError(null);
          mutation.mutate(values);
        }}
        disabled={mutation.isPending}
        scrollToFirstError
      >
        <Row gutter={[16, 0]}>
          <Col xs={24} md={12}>
            <Form.Item
              name="strategy"
              label={t('routing:settings.strategy')}
              rules={[{ required: true, message: t('common:validation.required') }]}
              extra={<Typography.Text type="secondary">{t('routing:settings.strategyHint')}</Typography.Text>}
            >
              <Select options={strategyOptions} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="maxAttempts"
              label={t('routing:settings.maxAttempts')}
              rules={[
                { required: true, message: t('common:validation.required') },
                integerRangeRule(1, 10, t('routing:settings.maxAttemptsRule')),
              ]}
            >
              <InputNumber min={1} max={10} precision={0} step={1} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="timeoutSeconds"
              label={t('routing:settings.timeoutSeconds')}
              rules={[
                { required: true, message: t('common:validation.required') },
                integerRangeRule(10, 1800, t('routing:settings.timeoutRule')),
              ]}
            >
              <InputNumber min={10} max={1800} precision={0} step={1} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="maxContextTokens"
              label={t('routing:settings.maxContextTokens')}
              rules={[optionalIntegerRule(1, t('routing:settings.contextRule'))]}
              extra={<Typography.Text type="secondary">{t('routing:settings.contextHint')}</Typography.Text>}
            >
              <InputNumber min={1} precision={0} step={1} placeholder={DASH} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="allowConversion"
              label={t('routing:settings.allowConversion')}
              valuePropName="checked"
              extra={<Typography.Text type="secondary">{t('routing:settings.conversionHint')}</Typography.Text>}
            >
              <Switch />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="allowContinuation"
              label={t('routing:settings.allowContinuation')}
              valuePropName="checked"
              extra={<Typography.Text type="secondary">{t('routing:settings.continuationHint')}</Typography.Text>}
            >
              <Switch />
            </Form.Item>
          </Col>
        </Row>

        <Flex vertical gap="middle">
          <Typography.Title level={5}>{t('routing:settings.channelsTitle')}</Typography.Title>
          {channelSettings.length === 0 ? (
            <Alert type="info" showIcon message={t('routing:settings.noChannels')} />
          ) : (
            <>
              <Alert type="info" showIcon message={t('routing:settings.mergeGap')} />
              {channelSettings.map((channelSetting, index) => (
                <Card
                  key={channelSetting.channelId ?? index}
                  size="small"
                  title={channelLabel(channelSetting, index)}
                >
                  <Form.Item name={['channels', index, 'channelId']} hidden>
                    <InputNumber />
                  </Form.Item>
                  <Row gutter={[16, 0]}>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'protocols']}
                        label={t('routing:settings.protocols')}
                      >
                        <Select mode="multiple" options={protocolOptions} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'weight']}
                        label={t('routing:settings.weight')}
                        rules={[optionalIntegerRule(0, t('routing:settings.weightRule'))]}
                      >
                        <InputNumber min={0} precision={0} step={1} placeholder={DASH} />
                      </Form.Item>
                    </Col>
                  </Row>

                  <Typography.Text type="secondary">
                    {t('routing:settings.priceHint')}
                  </Typography.Text>
                  <Row gutter={[16, 0]}>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'inputPriceMicro']}
                        label={t('routing:settings.inputPrice')}
                        rules={[priceRule]}
                      >
                        <Input inputMode="numeric" placeholder={DASH} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'outputPriceMicro']}
                        label={t('routing:settings.outputPrice')}
                        rules={[priceRule]}
                      >
                        <Input inputMode="numeric" placeholder={DASH} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'cacheReadPriceMicro']}
                        label={t('routing:settings.cacheReadPrice')}
                        rules={[priceRule]}
                      >
                        <Input inputMode="numeric" placeholder={DASH} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item
                        name={['channels', index, 'cacheWritePriceMicro']}
                        label={t('routing:settings.cacheWritePrice')}
                        rules={[priceRule]}
                      >
                        <Input inputMode="numeric" placeholder={DASH} />
                      </Form.Item>
                    </Col>
                  </Row>

                  <Typography.Text type="secondary">
                    {t('routing:settings.currentPrices', {
                      input: formatMicro(channelSetting.inputPriceMicro, locale),
                      output: formatMicro(channelSetting.outputPriceMicro, locale),
                      cacheRead: formatMicro(channelSetting.cacheReadPriceMicro, locale),
                      cacheWrite: formatMicro(channelSetting.cacheWritePriceMicro, locale),
                    })}
                  </Typography.Text>
                </Card>
              ))}
            </>
          )}
        </Flex>

        <Flex gap="small" wrap>
          <Button
            type="primary"
            htmlType="submit"
            icon={<SaveOutlined />}
            loading={mutation.isPending}
            disabled={mutation.isPending}
          >
            {t('routing:settings.save')}
          </Button>
        </Flex>
      </Form>
    </Flex>
  );
}
