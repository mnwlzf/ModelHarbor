// FR-RT-010/020, FR-UI-013: runtime eligibility preview using the real local planner.
import {
  Alert,
  Button,
  Col,
  Empty,
  Flex,
  Form,
  InputNumber,
  Row,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { PlayCircleOutlined } from '@ant-design/icons';
import { useMutation, useQuery } from '@tanstack/react-query';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import type { Candidate, Route } from '@/api/types';
import { api } from '@/api/endpoints';
import { candidateRate } from '@/lib/candidate-display';
import { DASH, formatMicro, formatNumber, formatRate } from '@/lib/format';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { RequestErrorAlert } from './RequestError';
import { isPreviewRejection } from '@/features/keys/helpers';
import { BusinessStateTag } from './StatusTags';
import {
  PROTOCOLS,
  formatLocale,
  nameOrId,
  routingKeys,
} from './routing-utils';

interface PreviewFormValues {
  keyId: number;
  protocol: string;
  input: number;
  output: number;
}

interface RouteEligibilityPreviewProps {
  route: Route;
}

export function RouteEligibilityPreview({ route }: RouteEligibilityPreviewProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const navigate = useNavigate();
  const [form] = Form.useForm<PreviewFormValues>();

  const keysQuery = useQuery({
    queryKey: routingKeys.keys(),
    queryFn: api.listKeys,
  });

  const keyOptions = (keysQuery.data ?? []).flatMap((keyItem) =>
    keyItem.id === undefined
      ? []
      : [
          {
            value: keyItem.id,
            label: (
              <Space size={4}>
                <Typography.Text>{keyItem.name}</Typography.Text>
                <BusinessStateTag state={toggleBusinessState(keyItem.enabled)} />
              </Space>
            ),
          },
        ],
  );

  const protocolOptions = PROTOCOLS.map((value) => ({
    value,
    label: enumLabel('protocol', value),
  }));

  const mutation = useMutation({
    mutationFn: (values: PreviewFormValues) => api.routeGatewayPreview(route.id, values),
  });

  const integerRule = {
    validator: async (_rule: unknown, value: unknown) => {
      if (value === null || value === undefined || value === '') return;
      if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) {
        throw new Error(t('routing:preview.integerRule'));
      }
    },
  };

  const navigationButton = (
    <Button type="primary" onClick={() => navigate('/keys')}>
      {t('routing:preview.noKeysAction')}
    </Button>
  );

  // FR-RT-013 / FR-PROTO-013: converted candidates need conversion-chain evidence and never
  // outrank native ones. The preview sends no body, so field-level convertibility is not checked.
  const hintAlert = (
    <Alert
      type="info"
      showIcon
      message={t('routing:preview.hint')}
      description={
        <Flex vertical gap={4}>
          <Typography.Text>{t('routing:preview.conversionHint')}</Typography.Text>
          <Typography.Text type="secondary">{t('routing:preview.bodyHint')}</Typography.Text>
        </Flex>
      }
    />
  );

  if (keysQuery.isPending) {
    return (
      <Flex vertical gap="middle">
        {hintAlert}
        <Skeleton active paragraph={{ rows: 4 }} />
      </Flex>
    );
  }

  if (keysQuery.isError) {
    return (
      <Flex vertical gap="middle">
        {hintAlert}
        <RequestErrorAlert
          error={keysQuery.error}
          title={t('routing:preview.keysErrorTitle')}
          action={
            <Button
              size="small"
              onClick={() => void keysQuery.refetch()}
              loading={keysQuery.isFetching}
              disabled={keysQuery.isFetching}
            >
              {t('common:action.retry')}
            </Button>
          }
        />
      </Flex>
    );
  }

  if (keyOptions.length === 0) {
    return (
      <Flex vertical gap="middle">
        {hintAlert}
        <Empty description={t('routing:preview.noKeys')} image={Empty.PRESENTED_IMAGE_SIMPLE}>
          {navigationButton}
        </Empty>
      </Flex>
    );
  }

  const result = mutation.data;
  const routeChannels = route.channels ?? [];
  // FR-RT-011/014: only render the smoothed success-rate column when the planner returned it;
  // an absent rate is unknown, never 0.
  const showSuccessRate =
    result?.candidates.some((candidate) => candidateRate(candidate) !== null) ?? false;
  const candidateColumns: TableColumnsType<Candidate> = [
    {
      title: t('routing:preview.candidateModel'),
      dataIndex: 'model',
      key: 'model',
      width: 160,
      render: (value: string) => (
        <Tooltip title={value}>
          <span className="mh-dp-wrap">{value || DASH}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:preview.source'),
      key: 'source',
      width: 260,
      render: (_value, candidate) => {
        const channel = routeChannels.find((item) => item.id === candidate.channelId);
        const source = t('routing:preview.candidateSource', {
          site: nameOrId(channel?.siteName, candidate.siteId),
          account: nameOrId(channel?.accountName, candidate.accountId),
          token: nameOrId(channel?.tokenName, candidate.tokenId),
        });
        return (
          <Tooltip title={source}>
            <span className="mh-dp-wrap">{source}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('routing:preview.upstreamModel'),
      dataIndex: 'upstreamModel',
      key: 'upstreamModel',
      width: 160,
      render: (value: string) => (
        <Tooltip title={value}>
          <span className="mh-dp-wrap">{value || DASH}</span>
        </Tooltip>
      ),
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      width: 180,
      render: (_value, candidate) => (
        <Space size={4} wrap>
          <Typography.Text>
            {t('routing:preview.protocolChain', {
              client: enumLabel('protocol', candidate.clientProtocol),
              upstream: enumLabel('protocol', candidate.upstreamProtocol),
            })}
          </Typography.Text>
          {candidate.converted ? (
            <Tag color="processing">{t('routing:preview.converted')}</Tag>
          ) : null}
        </Space>
      ),
    },
    {
      title: t('routing:preview.priority'),
      dataIndex: 'priority',
      key: 'priority',
      align: 'right',
      width: 88,
      render: (value: number) => (
        <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>
      ),
    },
    {
      title: t('routing:preview.reason'),
      key: 'reason',
      width: 180,
      render: (_value, candidate) => (
        <Tooltip title={candidate.reason}>
          <span className="mh-dp-status">
            <i
              className={`mh-dp-dot is-${candidate.reason === 'eligible' ? 'success' : 'default'}`}
            />
            {enumLabel('reason', candidate.reason)}
          </span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:preview.estimated'),
      key: 'estimated',
      align: 'right',
      width: 130,
      render: (_value, candidate) => (
        <span className="mh-dp-numeric">{formatMicro(candidate.estimatedMicro, locale)}</span>
      ),
    },
    {
      title: t('routing:preview.score'),
      key: 'score',
      align: 'right',
      width: 100,
      render: (_value, candidate) => (
        <span className="mh-dp-numeric">{formatRate(candidate.score, locale)}</span>
      ),
    },
    ...(showSuccessRate
      ? [
          {
            title: t('routing:preview.successRate'),
            key: 'successRate',
            align: 'right' as const,
            render: (_value: unknown, candidate: Candidate) => {
              const rate = candidateRate(candidate);
              // FR-RT-011/014: an absent rate is unknown, never 0.
              if (!rate) return <span className="mh-dp-secondary">{DASH}</span>;
              return (
                <Tooltip
                  title={t('routing:preview.successRateHint', {
                    rate: formatRate(rate.successRate, locale),
                    samples: rate.samples === null ? DASH : formatNumber(rate.samples, locale),
                  })}
                >
                  <span className="mh-dp-numeric">{formatRate(rate.successRate, locale)}</span>
                </Tooltip>
              );
            },
          },
        ]
      : []),
  ];

  return (
    <Flex vertical gap="middle">
      {hintAlert}

      <Form<PreviewFormValues>
        form={form}
        layout="vertical"
        initialValues={{
          keyId: keyOptions[0]?.value,
          protocol: 'chat',
          input: 0,
          output: 0,
        }}
        onFinish={(values) => mutation.mutate(values)}
        disabled={mutation.isPending}
        scrollToFirstError
      >
        <Row gutter={[16, 0]}>
          <Col xs={24} md={12}>
            <Form.Item
              name="keyId"
              label={t('routing:preview.key')}
              rules={[{ required: true, message: t('common:validation.required') }]}
            >
              <Select
                options={keyOptions}
                placeholder={t('routing:preview.keyPlaceholder')}
              />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="protocol"
              label={t('routing:preview.protocol')}
              rules={[{ required: true, message: t('common:validation.required') }]}
            >
              <Select options={protocolOptions} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="input"
              label={t('routing:preview.input')}
              rules={[
                { required: true, message: t('common:validation.required') },
                integerRule,
              ]}
            >
              <InputNumber min={0} precision={0} step={1} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="output"
              label={t('routing:preview.output')}
              rules={[
                { required: true, message: t('common:validation.required') },
                integerRule,
              ]}
            >
              <InputNumber min={0} precision={0} step={1} />
            </Form.Item>
          </Col>
        </Row>
        <Button
          type="primary"
          htmlType="submit"
          icon={<PlayCircleOutlined />}
          loading={mutation.isPending}
          disabled={mutation.isPending}
        >
          {t('routing:preview.run')}
        </Button>
      </Form>

      {mutation.isError ? (
        <RequestErrorAlert
          error={mutation.error}
          title={t('common:message.operationFailed')}
          action={isPreviewRejection(mutation.error) ? undefined : (
            <Button
              size="small"
              loading={mutation.isPending}
              disabled={mutation.isPending}
              onClick={() => {
                if (mutation.variables) mutation.mutate(mutation.variables);
              }}
            >
              {t('common:action.retry')}
            </Button>
          )}
        />
      ) : null}

      {result ? (
        <Flex vertical gap="small">
          <Typography.Title level={5}>{t('routing:preview.resultTitle')}</Typography.Title>
          <Typography.Text type="secondary">
            {t('routing:preview.routeVersion', {
              version: formatNumber(result.routeVersion, locale),
            })}
          </Typography.Text>
          <Typography.Text>
            {t('routing:preview.protocolSummary', {
              protocol: enumLabel('protocol', result.protocol),
              input: formatNumber(result.input, locale),
              output: formatNumber(result.output, locale),
            })}
          </Typography.Text>

          {result.noEligibleUpstream ? (
            <Alert type="warning" showIcon message={t('routing:preview.noEligible')} />
          ) : null}
          {result.degraded ? (
            <Alert type="warning" showIcon message={t('routing:preview.degraded')} />
          ) : null}

          <Typography.Title level={5}>{t('routing:preview.candidatesTitle')}</Typography.Title>
          {result.candidates.length > 0 ? (
            <Table<Candidate>
              className="mh-dp-table"
              rowKey={(candidate, index) =>
                `${candidate.channelId}:${candidate.clientProtocol}:${candidate.upstreamProtocol}:${index ?? 0}`
              }
              columns={candidateColumns}
              dataSource={result.candidates}
              size="small"
              tableLayout="fixed"
              scroll={{ x: 1476 }}
              pagination={false}
              locale={{ emptyText: t('common:table.empty') }}
            />
          ) : (
            <Typography.Text type="secondary">
              {t('routing:preview.noCandidates')}
            </Typography.Text>
          )}
        </Flex>
      ) : (
        <Typography.Text type="secondary">{t('routing:preview.empty')}</Typography.Text>
      )}
    </Flex>
  );
}
