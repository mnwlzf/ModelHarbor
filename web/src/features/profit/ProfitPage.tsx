import { useEffect, useState } from 'react';
import { ReloadOutlined } from '@ant-design/icons';
import { Alert, Button, DatePicker, Empty, Flex, Segmented, Skeleton, Table, Tabs, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { useQuery } from '@tanstack/react-query';
import dayjs from 'dayjs';
import { Link, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ProfitAmounts, ProfitReport } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDayKey, formatExactUsd, todayInZone } from '@/lib/format';
import { ConclusionBand, ReportError } from '../cost/report-parts';
import { LOOKBACK_DAYS, parseDateKey, presetRange, rangeViolations, shiftDay } from '../cost/report-range';
import { PROFIT_REPORT_QUERY_KEY, PROFIT_SETTINGS_PATH } from './profit-utils';

type DayRow = ProfitReport['days'][number];
type GroupRow = ProfitReport['groups'][number];

export default function ProfitPage() {
  const { t, i18n } = useTranslation(['profit', 'common']);
  const { timeZone } = useRuntime();
  const [params, setParams] = useSearchParams();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  const today = todayInZone(timeZone, new Date(now));
  const requested = params.get('profitPreset');
  const preset = requested === 'today' || requested === '30d' || requested === 'custom' ? requested : '7d';
  const defaults = presetRange(preset === 'custom' ? '7d' : preset, today);
  const rawStart = params.get('profitStart');
  const rawEnd = params.get('profitEnd');
  const start = preset === 'custom' ? (parseDateKey(rawStart) ?? defaults.start) : defaults.start;
  const end = preset === 'custom' ? (parseDateKey(rawEnd) ?? defaults.end) : defaults.end;
  const invalid = preset === 'custom' && ((rawStart !== null && !parseDateKey(rawStart)) ||
    (rawEnd !== null && !parseDateKey(rawEnd)) || rangeViolations(start, end, today).length > 0);
  const oldest = shiftDay(today, -LOOKBACK_DAYS);

  const setRange = (nextPreset: string, from = start, to = end) => {
    setParams((previous) => {
      const next = new URLSearchParams(previous);
      if (nextPreset === '7d') next.delete('profitPreset');
      else next.set('profitPreset', nextPreset);
      if (nextPreset === 'custom') {
        next.set('profitStart', from);
        next.set('profitEnd', to);
      } else {
        next.delete('profitStart');
        next.delete('profitEnd');
      }
      return next;
    }, { replace: true });
  };

  const query = useQuery({
    queryKey: [...PROFIT_REPORT_QUERY_KEY, start, end, timeZone],
    queryFn: () => api.profitReport({ start, end }),
    enabled: !invalid,
  });
  const report = query.data;
  const locale = i18n.language === 'en-US' ? 'en-US' : 'zh-CN';
  const money = (value?: string | null) => formatExactUsd(value, locale);
  const amountCell = (value: string | null) => <Typography.Text className="mh-dp-numeric">{money(value)}</Typography.Text>;
  const settings = <Link to={PROFIT_SETTINGS_PATH}>{t('report.openSettings')}</Link>;
  const refresh = () => void query.refetch();
  const missingCost = report && (report.costUsd === null || report.days.some((day) => day.costUsd === null));
  const dayAmounts: { key: keyof ProfitAmounts; label: string; hint: string }[] = [
    { key: 'revenueUsd', label: t('report.revenue'), hint: t('report.revenueHint') },
    { key: 'costUsd', label: t('report.cost'), hint: t('report.costHint') },
    { key: 'profitUsd', label: t('report.profit'), hint: t('report.profitHint') },
  ];
  const items = [
    ...dayAmounts.map(({ key, label, hint }) => ({ key, label, hint, value: money(report?.[key]) })),
    { key: 'excludedByGroupUsd', label: t('report.excludedGroups'), hint: t('report.excludedGroupsHint'), value: money(report?.excludedByGroupUsd) },
    { key: 'excludedByUserUsd', label: t('report.excludedUsers'), hint: t('report.excludedUsersHint'), value: money(report?.excludedByUserUsd) },
  ];
  const dayColumns: TableColumnsType<DayRow> = [
    { title: t('report.day'), dataIndex: 'day', render: (day: string) => formatDayKey(day) },
    ...dayAmounts.map(({ key, label }) => ({ title: label, dataIndex: key, align: 'right' as const, render: amountCell })),
  ];
  const groupColumns: TableColumnsType<GroupRow> = [
    { title: t('report.groupName'), dataIndex: 'groupName', ellipsis: true, render: (name: string) => name || DASH },
    { title: t('report.groupId'), dataIndex: 'groupId', width: 220, render: (id: string) => <Typography.Text copyable>{id}</Typography.Text> },
    { title: t('report.revenue'), dataIndex: 'revenueUsd', align: 'right', render: amountCell },
    { title: t('report.scope'), dataIndex: 'excluded', width: 160, render: (excluded: boolean) => excluded ? t('report.groupExcluded') : t('report.groupIncluded') },
  ];

  return (
    <Flex vertical gap="small" className="mh-dp-page">
      <Flex className="mh-dp-filters" align="center" gap="small" wrap>
        <Segmented size="small" value={preset} onChange={setRange} aria-label={t('report.range')} options={[
          { value: 'today', label: t('report.today') },
          { value: '7d', label: t('report.week') },
          { value: '30d', label: t('report.month') },
          { value: 'custom', label: t('report.custom') },
        ]} />
        {preset === 'custom' ? (
          <DatePicker.RangePicker size="small" allowClear={false} format="YYYY/MM/DD"
            aria-label={t('report.range')} value={invalid ? null : [dayjs(start), dayjs(end)]}
            disabledDate={(date) => {
              const key = date.format('YYYY-MM-DD');
              return key < oldest || key > today;
            }}
            onChange={(range) => {
              if (range?.[0] && range[1]) setRange('custom', range[0].format('YYYY-MM-DD'), range[1].format('YYYY-MM-DD'));
            }} />
        ) : null}
        <div className="mh-dp-toolbar-right">
          {settings}
          <Button size="small" icon={<ReloadOutlined />} disabled={invalid} loading={query.isFetching} onClick={refresh}>
            {t('common:action.refresh')}
          </Button>
        </div>
      </Flex>
      {invalid ? <Alert type="warning" showIcon message={t('report.invalidRange')} action={<Button size="small" onClick={() => setRange('7d')}>{t('report.resetRange')}</Button>} /> : null}
      {!invalid && query.isError ? <ReportError title={t('report.loadError')} error={query.error} onRetry={refresh} retrying={query.isFetching} triage={settings} /> : null}
      {!invalid && report?.status === 'unconfigured' ? <Alert type="info" showIcon message={t('report.unconfigured')} description={t('report.unconfiguredHelp')} action={settings} /> : null}
      {!invalid && report?.status === 'scope_required' ? <Alert type="info" showIcon message={t('report.scopeRequired')} description={t('report.scopeHelp')} action={settings} /> : null}
      {!invalid && report?.status === 'unavailable' ? <Alert type="warning" showIcon message={t('report.unavailable')} description={t('report.unavailableHelp')}
        action={<Button size="small" loading={query.isFetching} onClick={refresh}>{t('common:action.retry')}</Button>} /> : null}
      {!invalid && (report || (!query.isError && query.isPending)) ? (
        <Flex vertical className="mh-dp-panel" gap="small">
          <ConclusionBand items={items} loading={query.isPending} dense title={t('report.summary')}
            meta={report ? t('report.window', { start: formatDayKey(report.window.start), end: formatDayKey(report.window.end), timeZone: report.window.timeZone }) : undefined} />
          {missingCost ? <Alert type="info" showIcon message={t('report.partialHelp')} /> : null}
          {query.isPending ? <Skeleton active paragraph={{ rows: 6 }} /> : (
            <div className="mh-dp-table-scroll is-scrollable">
              <Tabs key={`${start}:${end}`} size="small" items={[
                { key: 'day', label: t('report.daily'), children: (
                  <Table<DayRow> size="small" sticky rowKey="day" columns={dayColumns} dataSource={report?.days}
                    scroll={{ x: 560 }} pagination={{ pageSize: 20, hideOnSinglePage: true }}
                    locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('report.noDays')} /> }} />
                ) },
                { key: 'group', label: t('report.groups'), children: (
                  <Table<GroupRow> size="small" sticky rowKey="groupId" columns={groupColumns} dataSource={report?.groups}
                    scroll={{ x: 650 }} pagination={{ pageSize: 20, hideOnSinglePage: true }}
                    locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('report.noGroups')} /> }} />
                ) },
              ]} />
            </div>
          )}
        </Flex>
      ) : null}
    </Flex>
  );
}
