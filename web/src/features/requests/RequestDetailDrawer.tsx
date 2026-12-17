import { useQuery } from '@tanstack/react-query';
import { Alert, Button, Card, Descriptions, Drawer, Empty, Flex, Skeleton, Space, Table, Tag, Timeline, Tooltip, Typography } from 'antd';
import type { DescriptionsProps, TableColumnsType } from 'antd';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Attempt, Candidate, KeyPolicy, RequestRecord, Usage } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText, requestIdOf } from '@/lib/errors';
import { candidateRate } from '@/lib/candidate-display';
import { DASH, formatDateTime, formatMicro, formatNumber, formatRate } from '@/lib/format';
import { protocolChain } from '@/lib/protocol-chain';
import { businessColor, businessLabel, enumLabel, requestBusinessState, toggleBusinessState } from '@/lib/status';
import {
  attemptConverted,
  attemptDiagnosticCode,
  attemptManagementEpoch,
  attemptProtocolInputs,
  diagnosticCodeLabelKey,
} from './attempt-display';

// FR-UI-015 请求详情：根记录、Key 快照（不含密钥）、候选链、尝试表与用量/费用来源。
// FR-RT-032 请求详情保存候选完整快照与每次尝试的站点/账号/Key、HTTP、耗时、usage、费用来源。
// HTTP 状态是网关的逻辑结果：流式请求可能已返回 200 后中途失败，必须同时看状态与尝试。
// FR-RT-036 用量来源标记在详情中保留，不把未报告的 token 补成 0。

interface RequestDetailDrawerProps {
  requestId: number;
  onClose: () => void;
}

function joinList(values?: Array<string | number>): string {
  return values && values.length > 0 ? values.join(', ') : DASH;
}

export default function RequestDetailDrawer({ requestId, onClose }: RequestDetailDrawerProps) {
  const { t } = useTranslation(['traffic', 'common']);
  const detail = useQuery({
    queryKey: ['request-detail', requestId],
    queryFn: () => api.requestDetail(requestId),
  });

  const requestIdText = detail.error ? requestIdOf(detail.error) : null;

  return (
    <Drawer
      open
      width="min(1120px, 100vw)"
      title={t('requests.detail.title', { id: requestId })}
      onClose={onClose}
      destroyOnHidden
    >
      {detail.isPending && <Skeleton active paragraph={{ rows: 12 }} />}
      {detail.isError && (
        <Alert
          type="error"
          showIcon
          message={t('requests.detail.loadError')}
          description={
            <Space direction="vertical" size={0}>
              <Typography.Text>{errorText(detail.error)}</Typography.Text>
              {requestIdText && (
                <Typography.Text type="secondary">
                  {t('requests.error.requestId', { requestId: requestIdText })}
                </Typography.Text>
              )}
            </Space>
          }
          action={
            <Button size="small" loading={detail.isFetching} onClick={() => void detail.refetch()}>
              {t('common:action.retry')}
            </Button>
          }
        />
      )}
      {detail.data && <RequestDetailContent record={detail.data} />}
    </Drawer>
  );
}

function RequestDetailContent({ record }: { record: RequestRecord }) {
  const { t, i18n } = useTranslation(['traffic', 'common']);
  const { timeZone } = useRuntime();
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const data = record.data;
  const keySnapshot = data.keySnapshot;
  const attempts = record.attempts ?? data.attempts ?? [];

  const businessState = requestBusinessState(record.status);
  const technicalStatus = enumLabel('request', record.status);

  const idText = (value?: number): string => (value !== undefined && value > 0 ? String(value) : DASH);
  const timeText = (value?: string | null): string =>
    !value || value.startsWith('0001-01-01') ? DASH : formatDateTime(value, locale, timeZone);
  const durationText = (value?: number): string =>
    value === undefined || value === null
      ? DASH
      : t('requests.value.milliseconds', { value: formatNumber(value, locale) });
  const httpText = (value?: number): string =>
    value !== undefined && value > 0
      ? t('requests.value.http', { status: formatNumber(value, locale) })
      : DASH;

  const codeLabel = (code?: string): string => {
    if (!code) return DASH;
    const reasonLabel = enumLabel('reason', code);
    if (reasonLabel === `${code}?` && i18n.exists(`errors:${code}`)) {
      return i18n.t(`errors:${code}`);
    }
    return reasonLabel;
  };

  const usageSourceLabels: Record<string, string> = {
    upstream_reported: t('requests.usageSource.upstream_reported'),
    mock: t('requests.usageSource.mock'),
  };
  const costSourceLabels: Record<string, string> = {
    rate_derived: t('requests.costSource.rate_derived'),
    actual_cost: t('requests.costSource.actual_cost'),
    quota_derived: t('requests.costSource.quota_derived'),
  };
  const sourceText = (value: string | undefined, labels: Record<string, string>): string => {
    if (!value) return DASH;
    return labels[value] ?? `${value}?`;
  };

  const usageText = (usage?: Usage, detail = false): string => {
    if (!usage) return DASH;
    const promptKnown = usage.promptTokens !== undefined && usage.promptTokens !== null;
    const completionKnown = usage.completionTokens !== undefined && usage.completionTokens !== null;
    const totalKnown = usage.totalTokens !== undefined && usage.totalTokens !== null;
    if (!promptKnown && !completionKnown && !totalKnown) return DASH;
    if (detail) {
      return t('requests.value.usageDetail', {
        prompt: promptKnown ? formatNumber(usage.promptTokens ?? null, locale) : DASH,
        completion: completionKnown ? formatNumber(usage.completionTokens ?? null, locale) : DASH,
        total: totalKnown ? formatNumber(usage.totalTokens ?? null, locale) : DASH,
      });
    }
    if (!promptKnown && !completionKnown) {
      return t('requests.value.usageTotalOnly', {
        total: formatNumber(usage.totalTokens ?? null, locale),
      });
    }
    return t('requests.value.usagePair', {
      prompt: promptKnown ? formatNumber(usage.promptTokens ?? null, locale) : DASH,
      completion: completionKnown ? formatNumber(usage.completionTokens ?? null, locale) : DASH,
    });
  };

  const snapshotItems = (snapshot: KeyPolicy): DescriptionsProps['items'] => {
    const scopeMode =
      snapshot.scope?.mode === 'all'
        ? t('requests.detail.keySnapshot.scopeModeAll')
        : snapshot.scope?.mode === 'allow'
          ? t('requests.detail.keySnapshot.scopeModeAllow')
          : snapshot.scope?.mode ?? DASH;
    return [
      { key: 'name', label: t('requests.detail.keySnapshot.name'), children: snapshot.name || DASH },
      { key: 'prefix', label: t('requests.detail.keySnapshot.prefix'), children: snapshot.prefix || DASH },
      {
        key: 'enabled',
        label: t('requests.detail.keySnapshot.enabled'),
        children: (
          <Tag color={businessColor(toggleBusinessState(snapshot.enabled))}>
            {businessLabel(toggleBusinessState(snapshot.enabled))}
          </Tag>
        ),
      },
      {
        key: 'revoked',
        label: t('requests.detail.keySnapshot.revoked'),
        children: snapshot.revoked ? t('requests.value.yes') : t('requests.value.no'),
      },
      {
        key: 'expiresAt',
        label: t('requests.detail.keySnapshot.expiresAt'),
        children: timeText(snapshot.expiresAt),
      },
      {
        key: 'siteIds',
        label: t('requests.detail.keySnapshot.siteIds'),
        children: joinList(snapshot.siteIds),
      },
      {
        key: 'accountIds',
        label: t('requests.detail.keySnapshot.accountIds'),
        children: joinList(snapshot.accountIds),
      },
      {
        key: 'tokenIds',
        label: t('requests.detail.keySnapshot.tokenIds'),
        children: joinList(snapshot.tokenIds),
      },
      {
        key: 'models',
        label: t('requests.detail.keySnapshot.models'),
        children: joinList(snapshot.models),
      },
      { key: 'scopeMode', label: t('requests.detail.keySnapshot.scopeMode'), children: scopeMode },
      {
        key: 'scopeAllow',
        label: t('requests.detail.keySnapshot.scopeAllow'),
        children: joinList(snapshot.scope?.allow),
      },
      {
        key: 'scopeExclude',
        label: t('requests.detail.keySnapshot.scopeExclude'),
        children: joinList(snapshot.scope?.exclude),
      },
      {
        key: 'sourceSite',
        label: t('requests.detail.keySnapshot.sourceSite'),
        children: joinList(snapshot.sourceRules?.site),
      },
      {
        key: 'sourceAccount',
        label: t('requests.detail.keySnapshot.sourceAccount'),
        children: joinList(snapshot.sourceRules?.account),
      },
      {
        key: 'sourceToken',
        label: t('requests.detail.keySnapshot.sourceToken'),
        children: joinList(snapshot.sourceRules?.token),
      },
      {
        key: 'minRate',
        label: t('requests.detail.keySnapshot.minRate'),
        children: formatRate(snapshot.minRate, locale),
      },
      {
        key: 'maxRate',
        label: t('requests.detail.keySnapshot.maxRate'),
        children: formatRate(snapshot.maxRate, locale),
      },
      {
        key: 'maxRpm',
        label: t('requests.detail.keySnapshot.maxRpm'),
        children: formatNumber(snapshot.maxRpm, locale),
      },
      {
        key: 'maxInflight',
        label: t('requests.detail.keySnapshot.maxInflight'),
        children: formatNumber(snapshot.maxInflight, locale),
      },
      {
        key: 'budget',
        label: t('requests.detail.keySnapshot.budget'),
        children: formatMicro(snapshot.budgetMicro, locale),
      },
      {
        key: 'maxRequest',
        label: t('requests.detail.keySnapshot.maxRequest'),
        children: formatMicro(snapshot.maxRequestMicro, locale),
      },
      {
        key: 'strategy',
        label: t('requests.detail.keySnapshot.strategy'),
        children: enumLabel('strategy', snapshot.strategy),
      },
      {
        key: 'version',
        label: t('requests.detail.keySnapshot.version'),
        children: snapshot.version !== undefined ? formatNumber(snapshot.version, locale) : DASH,
      },
      {
        key: 'createdAt',
        label: t('requests.detail.keySnapshot.createdAt'),
        children: timeText(snapshot.createdAt),
      },
      {
        key: 'lastUsedAt',
        label: t('requests.detail.keySnapshot.lastUsedAt'),
        children: timeText(snapshot.lastUsedAt),
      },
    ];
  };

  const decision = data.decision;
  const candidates = decision?.candidates ?? [];
  const decisionItems: DescriptionsProps['items'] = [
    {
      key: 'route',
      label: t('requests.detail.decisionRoute'),
      children: idText(decision?.routeId ?? record.routeId),
    },
    {
      key: 'routeVersion',
      label: t('requests.detail.decisionVersion'),
      children:
        decision?.routeVersion !== undefined && decision.routeVersion > 0
          ? formatNumber(decision.routeVersion, locale)
          : DASH,
    },
    {
      key: 'capturedAt',
      label: t('requests.detail.decisionCapturedAt'),
      children: timeText(decision?.capturedAt),
    },
    {
      key: 'degraded',
      label: t('requests.detail.decisionDegraded'),
      children: decision
        ? decision.degraded
          ? t('requests.value.yes')
          : t('requests.value.no')
        : DASH,
    },
  ];

  const candidateColumns: TableColumnsType<Candidate> = [
    {
      title: t('requests.detail.candidate.priority'),
      dataIndex: 'priority',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('requests.detail.candidate.path'),
      key: 'path',
      render: (_, candidate) =>
        t('requests.detail.candidate.pathValue', {
          site: idText(candidate.siteId),
          account: idText(candidate.accountId),
          token: idText(candidate.tokenId),
        }),
    },
    {
      title: t('requests.detail.candidate.model'),
      key: 'model',
      render: (_, candidate) =>
        candidate.model && candidate.upstreamModel && candidate.model !== candidate.upstreamModel
          ? t('requests.detail.candidate.modelValue', {
              model: candidate.model,
              upstreamModel: candidate.upstreamModel,
            })
          : candidate.model || candidate.upstreamModel || DASH,
    },
    {
      title: t('requests.detail.candidate.protocol'),
      key: 'protocol',
      render: (_, candidate) =>
        candidate.clientProtocol && candidate.upstreamProtocol && candidate.clientProtocol !== candidate.upstreamProtocol
          ? t('requests.detail.protocolChain', {
              client: enumLabel('protocol', candidate.clientProtocol),
              upstream: enumLabel('protocol', candidate.upstreamProtocol),
            })
          : enumLabel('protocol', candidate.clientProtocol || candidate.upstreamProtocol),
    },
    {
      title: t('requests.detail.candidate.reason'),
      dataIndex: 'reason',
      render: (value: string, candidate) => {
        const tag = (
          <Tag color={value === 'eligible' ? 'green' : 'default'}>{enumLabel('reason', value)}</Tag>
        );
        const rate = candidateRate(candidate);
        if (!rate) return tag;
        return (
          <Tooltip
            title={t('requests.detail.candidate.successRateHint', {
              rate: formatRate(rate.successRate, locale),
              samples: rate.samples === null ? DASH : formatNumber(rate.samples, locale),
            })}
          >
            {tag}
          </Tooltip>
        );
      },
    },
    {
      title: t('requests.detail.candidate.estimated'),
      dataIndex: 'estimatedMicro',
      align: 'right',
      render: (value: number | null | undefined) => formatMicro(value, locale),
    },
  ];

  // FR-RT-013: show client → upstream when the attempt was converted; otherwise a single
  // protocol label. FR-RT-032: fall back to the request protocol when the attempt omitted it.
  const attemptProtocolText = (attempt: Attempt): string => {
    const inputs = attemptProtocolInputs(attempt.data, data.protocol);
    const chain = inputs ? protocolChain(inputs.client, inputs.upstream) : null;
    if (!chain) return enumLabel('protocol', undefined);
    if (chain.converted) {
      return t('requests.detail.protocolChain', {
        client: enumLabel('protocol', chain.client),
        upstream: enumLabel('protocol', chain.upstream),
      });
    }
    return enumLabel('protocol', chain.client);
  };

  // FR-PROTO-014 / FR-I18N-006: the raw code stays visible; a localized label is added when known.
  const diagnosticLabel = (code: string): string | null => {
    const key = diagnosticCodeLabelKey(code);
    return i18n.exists(key) ? i18n.t(key) : null;
  };

  const attemptItems = (attempt: Attempt): DescriptionsProps['items'] => {
    const items: DescriptionsProps['items'] = [
      {
        key: 'siteId',
        label: t('requests.detail.attempt.siteId'),
        children: idText(attempt.data.siteId),
      },
      {
        key: 'accountId',
        label: t('requests.detail.attempt.accountId'),
        children: idText(attempt.data.accountId),
      },
      {
        key: 'tokenId',
        label: t('requests.detail.attempt.tokenId'),
        children: idText(attempt.tokenId),
      },
      {
        key: 'upstreamModel',
        label: t('requests.detail.attempt.upstreamModel'),
        children: attempt.data.upstreamModel || DASH,
      },
      {
        key: 'protocol',
        label: t('common:field.protocol'),
        children: (
          <Space size={4} wrap>
            <Typography.Text>{attemptProtocolText(attempt)}</Typography.Text>
            {attemptConverted(attempt.data) ? (
              <Tag color="processing">{t('routing:preview.converted')}</Tag>
            ) : null}
          </Space>
        ),
      },
      {
        key: 'http',
        label: t('requests.detail.attempt.http'),
        children: httpText(attempt.data.httpStatus),
      },
      {
        key: 'duration',
        label: t('common:field.duration'),
        children: (
          <span className="mh-log-numeric">{durationText(attempt.data.durationMs)}</span>
        ),
      },
      {
        key: 'ttft',
        label: t('requests.detail.attempt.ttft'),
        children:
          attempt.data.ttftMs !== undefined && attempt.data.ttftMs !== null ? (
            <span className="mh-log-numeric">{durationText(attempt.data.ttftMs)}</span>
          ) : (
            DASH
          ),
      },
      {
        key: 'bytes',
        label: t('requests.detail.attempt.bytes'),
        children:
          attempt.data.bytes !== undefined && attempt.data.bytes !== null
            ? formatNumber(attempt.data.bytes, locale)
            : DASH,
      },
      {
        key: 'usage',
        label: t('requests.table.usage'),
        children: usageText(attempt.data.usage, true),
        span: 'filled',
      },
      {
        key: 'costMicro',
        label: t('requests.detail.attempt.costMicro'),
        children: formatMicro(attempt.data.costMicro, locale),
      },
      {
        key: 'errorCode',
        label: t('requests.detail.attempt.errorCode'),
        children: codeLabel(attempt.data.errorCode),
      },
    ];
    const diagnostic = attemptDiagnosticCode(attempt.data);
    if (diagnostic) {
      const label = diagnosticLabel(diagnostic);
      items.push({
        key: 'diagnosticCode',
        label: t('requests.detail.attempt.diagnosticCode'),
        children: (
          <Tooltip title={t('requests.detail.attempt.diagnosticHint')}>
            <Space size={4} wrap>
              {label ? <Typography.Text>{label}</Typography.Text> : null}
              <Typography.Text code>{diagnostic}</Typography.Text>
            </Space>
          </Tooltip>
        ),
      });
    }
    const epoch = attemptManagementEpoch(attempt.data);
    if (epoch !== null) {
      items.push({
        key: 'managementEpoch',
        label: t('requests.detail.attempt.managementEpoch'),
        children: `#${formatNumber(epoch, locale)}`,
      });
    }
    return items;
  };

  const overviewItems: DescriptionsProps['items'] = [
    {
      key: 'id',
      label: t('requests.detail.requestId'),
      children: <Typography.Text copyable={{ text: String(record.id) }}>{String(record.id)}</Typography.Text>,
    },
    {
      key: 'startedAt',
      label: t('requests.table.startedAt'),
      children: timeText(record.startedAt),
    },
    {
      key: 'businessState',
      label: t('requests.detail.businessState'),
      children: <Tag color={businessColor(businessState)}>{businessLabel(businessState)}</Tag>,
    },
    { key: 'technicalStatus', label: t('requests.detail.technicalStatus'), children: technicalStatus },
    {
      key: 'http',
      label: <Tooltip title={t('requests.table.httpHint')}>{t('requests.detail.http')}</Tooltip>,
      children: httpText(data.httpStatus),
    },
    { key: 'model', label: t('common:field.model'), children: data.model || DASH },
    { key: 'protocol', label: t('common:field.protocol'), children: enumLabel('protocol', data.protocol) },
    {
      key: 'stream',
      label: t('requests.detail.stream'),
      children: data.stream
        ? t('requests.detail.streamTrue')
        : t('requests.detail.streamFalse'),
    },
    { key: 'duration', label: t('common:field.duration'), children: durationText(data.durationMs) },
    {
      key: 'keyName',
      label: t('requests.detail.keyName'),
      children: data.keyName || keySnapshot?.name || DASH,
    },
    { key: 'keyId', label: t('requests.detail.keyId'), children: idText(record.keyId) },
    {
      key: 'routeId',
      label: t('requests.detail.routeId'),
      children: idText(record.routeId ?? data.decision?.routeId),
    },
    { key: 'errorCode', label: t('requests.detail.errorCode'), children: codeLabel(data.errorCode) },
    {
      key: 'reserved',
      label: t('requests.detail.reserved'),
      children: formatMicro(record.reservedMicro, locale),
    },
    {
      key: 'settled',
      label: t('requests.detail.settled'),
      children: formatMicro(record.settledMicro, locale),
    },
  ];

  const usageItems: DescriptionsProps['items'] = [
    { key: 'usage', label: t('requests.detail.usage'), children: usageText(data.usage, true) },
    {
      key: 'usageSource',
      label: t('requests.detail.usageSource'),
      children: sourceText(data.usage?.source, usageSourceLabels),
    },
    {
      key: 'costSource',
      label: t('requests.detail.costSource'),
      children: sourceText(data.costSource, costSourceLabels),
    },
  ];

  const streamHttpWarning =
    data.stream === true && data.httpStatus === 200 && record.status !== 'succeeded';

  const timelineColor = (status: string): string => {
    const state = requestBusinessState(status);
    if (state === 'available') return 'green';
    if (state === 'pending') return 'blue';
    return 'red';
  };

  return (
    <Flex vertical gap="middle">
      {streamHttpWarning && (
        <Alert
          type="warning"
          showIcon
          message={t('requests.detail.streamHttpWarning', {
            status: data.httpStatus,
            statusLabel: technicalStatus,
          })}
        />
      )}

      <div className="mh-log-detail-summary">
        <div className="mh-log-detail-metric">
          <span className="mh-log-detail-label">{t('requests.detail.businessState')}</span>
          <span className="mh-log-detail-value">
            <Tag color={businessColor(businessState)}>{businessLabel(businessState)}</Tag>
          </span>
          <span className="mh-log-detail-note">{technicalStatus}</span>
        </div>
        <div className="mh-log-detail-metric">
          <span className="mh-log-detail-label">{t('common:field.duration')}</span>
          <span className="mh-log-detail-value mh-log-numeric">
            {durationText(data.durationMs)}
          </span>
          {data.errorCode ? (
            <span className="mh-log-detail-note">{codeLabel(data.errorCode)}</span>
          ) : null}
        </div>
        <div className="mh-log-detail-metric">
          <span className="mh-log-detail-label">{t('requests.table.attempts')}</span>
          <span className="mh-log-detail-value mh-log-numeric">
            {formatNumber(attempts.length, locale)}
          </span>
        </div>
        <div className="mh-log-detail-metric">
          <span className="mh-log-detail-label">{t('requests.detail.settled')}</span>
          <span className="mh-log-detail-value mh-log-numeric">
            {formatMicro(record.settledMicro, locale)}
          </span>
          {record.reservedMicro !== null && record.reservedMicro !== undefined ? (
            <span className="mh-log-detail-note">
              {t('requests.table.reservedShort', {
                value: formatMicro(record.reservedMicro, locale),
              })}
            </span>
          ) : null}
        </div>
        <div className="mh-log-detail-metric">
          <span className="mh-log-detail-label">{t('requests.detail.decisionVersion')}</span>
          <span className="mh-log-detail-value mh-log-numeric">
            {decision?.routeVersion !== undefined && decision.routeVersion > 0
              ? `v${formatNumber(decision.routeVersion, locale)}`
              : DASH}
          </span>
          <span className="mh-log-detail-note">
            {t('requests.detail.decisionRoute')}{' '}
            {idText(decision?.routeId ?? record.routeId)}
          </span>
        </div>
      </div>

      <Card size="small" title={t('requests.detail.overview')}>
        <Descriptions size="small" column={{ xs: 1, sm: 2, md: 3 }} items={overviewItems} />
      </Card>

      <Card size="small" title={t('requests.detail.usageCost')}>
        <Descriptions size="small" column={{ xs: 1, sm: 2 }} items={usageItems} />
      </Card>

      <Card size="small" title={t('requests.detail.keySnapshotTitle')}>
        {keySnapshot ? (
          <Descriptions
            size="small"
            column={{ xs: 1, sm: 2, md: 3 }}
            items={snapshotItems(keySnapshot)}
          />
        ) : (
          <Typography.Text type="secondary">{t('requests.detail.noKeySnapshot')}</Typography.Text>
        )}
      </Card>

      <section>
        <h3 className="mh-log-section-title">
          {t('requests.detail.attemptsTitle', {
            count: formatNumber(attempts.length, locale),
          })}
        </h3>
        {attempts.length === 0 ? (
          <Alert
            type="warning"
            showIcon
            message={t('requests.detail.noAttempts')}
            description={data.errorCode ? codeLabel(data.errorCode) : undefined}
          />
        ) : (
          <Timeline
            items={attempts.map((attempt) => ({
              color: timelineColor(attempt.status),
              content: (
                <Card
                  size="small"
                  className="mh-log-attempt-card"
                  title={
                    <span className="mh-log-attempt-title">
                      <Space wrap size={8}>
                        <span className="mh-log-attempt-index">
                          {t('requests.detail.attempt.ordinal', {
                            sequence: formatNumber(attempt.sequence, locale),
                          })}
                        </span>
                        <Tag color={businessColor(requestBusinessState(attempt.status))}>
                          {enumLabel('request', attempt.status)}
                        </Tag>
                        {attempt.data.switched ? (
                          <Tag color="orange">{t('requests.detail.attempt.switched')}</Tag>
                        ) : null}
                      </Space>
                    </span>
                  }
                  extra={
                    <span className="mh-log-attempt-extra">
                      <Typography.Text type="secondary" className="mh-log-numeric">
                        {durationText(attempt.data.durationMs)} ·{' '}
                        {httpText(attempt.data.httpStatus)}
                      </Typography.Text>
                    </span>
                  }
                >
                  <Descriptions
                    size="small"
                    column={{ xs: 1, sm: 2, md: 3 }}
                    items={attemptItems(attempt)}
                  />
                </Card>
              ),
            }))}
          />
        )}
      </section>

      <details className="mh-log-notes">
        <summary>
          {t('requests.detail.decisionSummary', {
            count: formatNumber(candidates.length, locale),
          })}
        </summary>
        <Space direction="vertical" size="middle" className="mt-3">
          <Descriptions size="small" column={{ xs: 1, sm: 2, md: 4 }} items={decisionItems} />
          {candidates.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={t('requests.detail.noCandidates')}
            />
          ) : (
            <Table<Candidate>
              rowKey={(candidate) =>
                `${candidate.routeId}-${candidate.channelId}-${candidate.tokenId}-${candidate.siteId}-${candidate.accountId}`
              }
              size="small"
              pagination={false}
              sticky
              scroll={{ x: 900 }}
              dataSource={candidates}
              columns={candidateColumns}
            />
          )}
        </Space>
      </details>
    </Flex>
  );
}
