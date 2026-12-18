import { useMemo } from 'react';
import { Alert, Button, Descriptions, Flex, Skeleton, Tag, Tabs, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { KeyItem, KeySources } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import {
  BudgetSummary,
  ErrorDetail,
  KeyStatusTag,
  ModelScopeSummary,
  PreviewErrorAlert,
  PreviewResult,
  RateLimitsText,
  RateWindowText,
  SourceScopeSummary,
} from './parts';
import { buildSourceIndex, formatLocale, previewDraft } from './helpers';

interface KeyDetailProps {
  row: KeyItem;
  sources: KeySources | undefined;
  sourcesLoading: boolean;
  sourcesError: unknown;
  onSourcesRetry: () => void;
}

export default function KeyDetail({
  row,
  sources,
  sourcesLoading,
  sourcesError,
  onSourcesRetry,
}: KeyDetailProps) {
  const { t, i18n } = useTranslation(['keys', 'common']);
  const { timeZone } = useRuntime();
  const locale = formatLocale(i18n.language);
  const sourceIndex = useMemo(() => buildSourceIndex(sources), [sources]);
  const draft = useMemo(() => previewDraft(row), [row]);

  const previewQuery = useQuery({
    queryKey: ['keys', 'preview', row.id ?? 0, row.version ?? 0, JSON.stringify(draft)],
    queryFn: () => api.previewKey(draft),
    retry: false,
  });

  const sourceIdsCount =
    (row.siteIds?.length ?? 0) + (row.accountIds?.length ?? 0) + (row.tokenIds?.length ?? 0);

  const overviewItems = [
    {
      key: 'prefix',
      label: t('detail.prefix'),
      children: row.prefix ? <Typography.Text code>{row.prefix}</Typography.Text> : DASH,
    },
    { key: 'status', label: t('common:field.status'), children: <KeyStatusTag policy={row} /> },
    {
      key: 'version',
      label: t('common:field.version'),
      children: row.version === null || row.version === undefined ? DASH : String(row.version),
    },
    {
      key: 'expiresAt',
      label: t('detail.expiresAt'),
      children: row.expiresAt ? formatDateTime(row.expiresAt, locale, timeZone) : t('detail.neverExpires'),
    },
    {
      key: 'strategy',
      label: t('detail.strategy'),
      children: row.strategy ? enumLabel('strategy', row.strategy) : t('detail.followRoute'),
    },
    {
      key: 'rateWindow',
      label: t('detail.rateWindow'),
      children: <RateWindowText minRate={row.minRate} maxRate={row.maxRate} locale={locale} />,
    },
    {
      key: 'rateLimits',
      label: t('detail.rateLimits'),
      children: <RateLimitsText maxRpm={row.maxRpm} maxInflight={row.maxInflight} locale={locale} />,
    },
    {
      key: 'budget',
      label: t('detail.budget'),
      children: (
        <BudgetSummary
          budgetMicro={row.budgetMicro}
          maxRequestMicro={row.maxRequestMicro}
          locale={locale}
        />
      ),
    },
    {
      key: 'modelScope',
      label: t('detail.modelScope'),
      children: <ModelScopeSummary policy={row} />,
      span: 2,
    },
    {
      key: 'visibleModels',
      label: t('detail.visibleModels'),
      children: t('detail.visibleModelsValue', { count: row.visibleModelCount }),
    },
    {
      key: 'sourceScope',
      label: t('detail.sourceScope'),
      children: <SourceScopeSummary policy={row} summary={row.sourcesSummary} />,
    },
    {
      key: 'createdAt',
      label: t('detail.createdAt'),
      children: formatDateTime(row.createdAt, locale, timeZone),
    },
    {
      key: 'lastUsedAt',
      label: t('detail.lastUsedAt'),
      children: row.lastUsedAt
        ? formatDateTime(row.lastUsedAt, locale, timeZone)
        : t('detail.neverUsed'),
    },
  ];

  const sourceRuleRows = [
    {
      key: 'site',
      label: t('editor.source.rulesSite'),
      values: row.sourceRules?.site ?? [],
    },
    {
      key: 'account',
      label: t('editor.source.rulesAccount'),
      values: row.sourceRules?.account ?? [],
    },
    {
      key: 'token',
      label: t('editor.source.rulesToken'),
      values: row.sourceRules?.token ?? [],
    },
  ];

  const tabs = [
    {
      key: 'overview',
      label: t('detail.tabs.overview'),
      children: (
        <Descriptions size="small" bordered column={2} items={overviewItems} />
      ),
    },
    {
      key: 'models',
      label: t('detail.tabs.models'),
      children: (
        <Flex vertical gap="middle">
          <Flex vertical gap="small">
            <Typography.Text strong>
              {t('detail.visibleModelsValue', { count: row.visibleModelCount })}
            </Typography.Text>
            <ModelScopeSummary policy={row} />
          </Flex>
          <Alert type="info" showIcon message={t('detail.preview.note')} />
          <Typography.Text strong>{t('detail.preview.title')}</Typography.Text>
          {previewQuery.isPending ? <Skeleton active paragraph={{ rows: 4 }} /> : null}
          {previewQuery.isError ? (
            <PreviewErrorAlert
              error={previewQuery.error}
              onRetry={() => {
                void previewQuery.refetch();
              }}
            />
          ) : null}
          {previewQuery.data ? <PreviewResult preview={previewQuery.data} /> : null}
        </Flex>
      ),
    },
    {
      key: 'sources',
      label: t('detail.tabs.sources'),
      children: (
        <Flex vertical gap="middle">
          <SourceScopeSummary policy={row} summary={row.sourcesSummary} />
          {sourcesLoading && !sources ? <Skeleton active paragraph={{ rows: 3 }} /> : null}
          {sourcesError && !sources ? (
            <Alert
              type="error"
              showIcon
              message={t('common:state.errorTitle')}
              description={<ErrorDetail error={sourcesError} />}
              action={
                <Button size="small" onClick={onSourcesRetry}>
                  {t('common:action.retry')}
                </Button>
              }
            />
          ) : null}
          <Flex vertical gap="small">
            <Typography.Text strong>{t('detail.sources.ids')}</Typography.Text>
            {sourceIdsCount === 0 ? (
              <Typography.Text type="secondary">{t('list.sources.unrestricted')}</Typography.Text>
            ) : (
              <Flex wrap gap="small">
                {(row.siteIds ?? []).map((id) => {
                  const site = sourceIndex.siteById.get(id);
                  return (
                    <Tag key={`site:${id}`}>
                      {site ? site.name : t('editor.source.missingRef', { id })}
                    </Tag>
                  );
                })}
                {(row.accountIds ?? []).map((id) => {
                  const found = sourceIndex.accountById.get(id);
                  return (
                    <Tag key={`account:${id}`}>
                      {found
                        ? t('editor.source.accountLabel', {
                            site: found.site.name,
                            account: found.account.name,
                          })
                        : t('editor.source.missingRef', { id })}
                    </Tag>
                  );
                })}
                {(row.tokenIds ?? []).map((id) => {
                  const found = sourceIndex.tokenById.get(id);
                  return (
                    <Tag key={`token:${id}`}>
                      {found
                        ? t('editor.source.tokenLabel', {
                            site: found.site.name,
                            account: found.account.name,
                            token: found.token.name,
                          })
                        : t('editor.source.missingRef', { id })}
                    </Tag>
                  );
                })}
              </Flex>
            )}
          </Flex>
          <Flex vertical gap="small">
            <Typography.Text strong>{t('detail.sources.rules')}</Typography.Text>
            <Descriptions
              size="small"
              bordered
              column={1}
              items={sourceRuleRows.map((entry) => ({
                key: entry.key,
                label: entry.label,
                children:
                  entry.values.length > 0 ? (
                    <Flex wrap gap="small">
                      {entry.values.map((rule) => (
                        <Tag key={rule}>{rule}</Tag>
                      ))}
                    </Flex>
                  ) : (
                    <Typography.Text type="secondary">{t('detail.none')}</Typography.Text>
                  ),
              }))}
            />
          </Flex>
        </Flex>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      {/* FR-UX-019: the drawer header uses the shared data-page detail metrics, so the
          first screen of the drawer answers "is it usable, what does it see, when". */}
      <div className="mh-dp-detail-summary">
        <div className="mh-dp-detail-metric">
          <span className="mh-dp-detail-label">{t('common:field.status')}</span>
          <span className="mh-dp-detail-value">
            <KeyStatusTag policy={row} />
          </span>
        </div>
        <div className="mh-dp-detail-metric">
          <span className="mh-dp-detail-label">{t('detail.visibleModels')}</span>
          <span className="mh-dp-detail-value mh-dp-numeric">
            {t('detail.visibleModelsValue', { count: row.visibleModelCount })}
          </span>
        </div>
        <div className="mh-dp-detail-metric">
          <span className="mh-dp-detail-label">{t('detail.expiresAt')}</span>
          <span className="mh-dp-detail-value">
            {row.expiresAt ? formatDateTime(row.expiresAt, locale, timeZone) : t('detail.neverExpires')}
          </span>
        </div>
        <div className="mh-dp-detail-metric">
          <span className="mh-dp-detail-label">{t('detail.lastUsedAt')}</span>
          <span className="mh-dp-detail-value">
            {row.lastUsedAt
              ? formatDateTime(row.lastUsedAt, locale, timeZone)
              : t('detail.neverUsed')}
          </span>
        </div>
      </div>
      <Tabs items={tabs} />
    </Flex>
  );
}
