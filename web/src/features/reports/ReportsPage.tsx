import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Col, Empty, Flex, Progress, Row, Segmented, Skeleton, Statistic, Table, Tag, Tooltip, Typography } from 'antd';
import { ArrowRightOutlined, ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { ConsumptionDay, ConsumptionGroup } from '@/api/types';
import { DASH, formatCacheHitRate, formatCoverage, formatDateTime, formatNumber, formatUsd } from '@/lib/format';
import { useReportFilters } from '../cost/use-report-filters';
import { ReportError } from '../cost/report-parts';
import ReportFilterToolbar from '../pricing/ReportFilterToolbar';
import { reportDetailLink, tokenVolume } from './report-data';

// FR-UI-026: read-only overview of local reports, with shared business dates and drill-downs.
export default function ReportsPage() {
  const { t, i18n } = useTranslation(['reports', 'common']);
  const locale = i18n.resolvedLanguage === 'en-US' ? 'en-US' : 'zh-CN';
  const controller = useReportFilters('report');
  const { range, filters, timeZone } = controller;
  const enabled = range.violations.length === 0;
  const consumption = useQuery({ queryKey: ['consumption', 'report', controller.query], queryFn: () => api.consumption(controller.query), enabled });
  const cache = useQuery({ queryKey: ['cache', 'report', controller.query], queryFn: () => api.cache(controller.query), enabled });
  const report = consumption.data;
  const totals = report?.totals;
  const cacheTotals = cache.data?.totals;
  const number = (value?: number) => value === undefined ? DASH : formatNumber(value, locale);
  const totalTokens = totals ? tokenVolume(totals) : undefined;
  const dimension = controller.getExtra('Rank');
  const rank = dimension === 'accounts' || dimension === 'keys' ? dimension : 'sites';
  const sortGroups = (groups: ConsumptionGroup[]) => [...groups].filter((group) => tokenVolume(group) > 0).sort((a, b) => tokenVolume(b) - tokenVolume(a));
  const detail = (path: '/cost' | '/cache' | '/pricing') => reportDetailLink(path, range, filters);
  const rankList = (groups: ConsumptionGroup[]) => {
    const rows = sortGroups(groups).slice(0, 6);
    return rows.length ? <Flex vertical gap="small">
      {rows.map((row) => {
        const count = tokenVolume(row);
        const share = totalTokens ? count * 100 / totalTokens : 0;
        const filterable = row.kind === 'model' ? Boolean(row.name) : row.id > 0;
        return <Flex vertical key={JSON.stringify([row.kind, row.id, row.name, row.siteId, row.accountId])}>
          <Flex justify="space-between" gap="small" align="baseline" wrap>
            {filterable ? <Button type="link" size="small" onClick={() => controller.selectGroup(row.kind, row)}>{row.name || DASH}</Button> : <Typography.Text>{row.name || DASH}</Typography.Text>}
            <Typography.Text className="mh-dp-numeric">{t('rankValue', { count: number(count), share: new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 1 }).format(share / 100) })}</Typography.Text>
          </Flex>
          {row.detail && <Typography.Text type="secondary">{row.detail}</Typography.Text>}
          <Progress percent={share} size="small" showInfo={false} />
        </Flex>;
      })}
    </Flex> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('rankEmpty')} />;
  };

  const metric = controller.getExtra('Trend') === 'requests' ? 'requests' : 'tokens';
  const dailyValue = (day: ConsumptionDay) => metric === 'requests' ? day.requests : tokenVolume(day);
  const max = Math.max(0, ...(report?.days.map(dailyValue) ?? []));

  return <Flex vertical gap="middle">
    <Flex justify="space-between" align="center" wrap gap="small">
      <Flex vertical>
        <Typography.Title level={3} className="m-0">{t('title')}</Typography.Title>
        <Typography.Text type="secondary">{t('intro')}</Typography.Text>
      </Flex>
      {report && <Typography.Text type="secondary">{t('generated', { time: formatDateTime(report.generatedAt, locale, timeZone) })}</Typography.Text>}
    </Flex>
    <ReportFilterToolbar controller={controller} onClearAll={controller.clearFilters} right={<Button icon={<ReloadOutlined />} disabled={!enabled} loading={consumption.isFetching || cache.isFetching} onClick={() => { void consumption.refetch(); void cache.refetch(); }}>{t('common:action.refresh')}</Button>} />
    <Typography.Text type="secondary">{t('common:filter.windowSummary', { start: range.start, end: range.end, days: number(range.days), timeZone })}</Typography.Text>
    {enabled && consumption.isError && <ReportError title={t('usageError')} error={consumption.error} onRetry={() => void consumption.refetch()} retrying={consumption.isFetching} />}
    {enabled && cache.isError && <ReportError title={t('cacheError')} error={cache.error} onRetry={() => void cache.refetch()} retrying={cache.isFetching} />}
    {enabled && report?.freshness.paused && <Alert type="warning" showIcon message={t('paused')} />}
    {enabled && (consumption.isLoading && !report ? <Skeleton active paragraph={{ rows: 7 }} /> : <>
      <Row gutter={[12, 12]}>
        {[
          { label: t('requests'), value: number(totals?.requests), hint: t('requestsHint') },
          { label: t('tokens'), value: number(totalTokens), hint: t('tokensHint') },
          { label: t('actual'), value: formatUsd(totals?.combinedActualUsd, locale), hint: filters.keyId === undefined ? t('actualHint') : t('actualKeyHint') },
          { label: t('cacheHit'), value: cacheTotals && !cache.isError ? formatCacheHitRate(cacheTotals, locale) : DASH, hint: t('cacheHint') },
          { label: t('coverage'), value: totals ? formatCoverage(totals, locale) : DASH, hint: t('coverageHint') },
        ].map(({ label, value, hint }) => <Col key={label} xs={24} sm={12} lg={8} xl={{ flex: '1 1 0' }}><Card size="small"><Statistic title={<Tooltip title={hint}><span tabIndex={0}>{label}</span></Tooltip>} value={value} /></Card></Col>)}
      </Row>
      {report && <>
        <Row gutter={[12, 12]}>
          <Col xs={24} lg={12}><Card title={t('modelRank')} extra={<Tag>{t('topSix')}</Tag>}><Typography.Paragraph type="secondary">{t('rankHint')}</Typography.Paragraph>{rankList(report.models)}</Card></Col>
          <Col xs={24} lg={12}><Card title={t('sourceRank')} extra={<Tag>{t('topSix')}</Tag>}>
            <Flex vertical gap="small">
              <Segmented value={rank} aria-label={t('sourceRank')} options={[{ value: 'sites', label: t('rankSites') }, { value: 'accounts', label: t('rankAccounts') }, { value: 'keys', label: t('rankKeys') }]} onChange={(value) => controller.setExtra('Rank', value)} />
              {rankList(report[rank])}
            </Flex>
          </Card></Col>
        </Row>
        <Card title={t('activity')} extra={<Segmented value={metric} aria-label={t('activity')} options={[{ value: 'tokens', label: t('tokens') }, { value: 'requests', label: t('requests') }]} onChange={(value) => controller.setExtra('Trend', value)} />}>
          <Table<ConsumptionDay> rowKey="day" size="small" pagination={false} dataSource={report.days} scroll={{ x: 650 }} columns={[
            { title: t('day'), dataIndex: 'day', width: 116 },
            { title: metric === 'requests' ? t('requests') : t('tokens'), key: 'volume', render: (_, day) => <Flex vertical><Typography.Text className="mh-dp-numeric">{number(dailyValue(day))}</Typography.Text><Progress percent={max ? dailyValue(day) * 100 / max : 0} showInfo={false} size="small" /></Flex> },
            { title: t('actual'), key: 'actual', align: 'right', width: 155, render: (_, day) => formatUsd(day.combinedActualUsd, locale) },
            { title: t('common:field.status'), key: 'state', width: 105, render: (_, day) => <Tag color={day.state === 'partial' ? 'warning' : day.state === 'settled' ? 'success' : 'default'}>{{ settled: t('settled'), partial: t('partial'), empty: t('emptyDay'), today: t('today') }[day.state] ?? DASH}</Tag> },
          ]} />
        </Card>
      </>}
      <Card size="small" title={t('details')}>
        <Flex wrap gap="middle">
          <Link to={detail('/cost')}>{t('common:nav.cost')} <ArrowRightOutlined /></Link>
          <Link to={detail('/cache')}>{t('common:nav.cache')} <ArrowRightOutlined /></Link>
          {filters.keyId === undefined ? <Link to={detail('/pricing')}>{t('common:nav.pricing')} <ArrowRightOutlined /></Link> : <Typography.Text type="secondary">{t('priceKeyHint')}</Typography.Text>}
        </Flex>
      </Card>
    </>)}
  </Flex>;
}
