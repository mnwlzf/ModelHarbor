import { useEffect, useState } from 'react';
import { Button, Drawer, Result, Skeleton, Space, Tabs, Tag, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { Site } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatUsd } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { AccountsTab } from './AccountsTab';
import { SyncTab } from './SyncTab';
import { ErrorAlert, upstreamLocale } from './shared';

interface SiteDetailDrawerProps {
  open: boolean;
  site: Site | undefined;
  loading: boolean;
  loadError?: unknown;
  onRetry?: () => void;
  onClose: () => void;
}

// FR-UI-012: the drawer is addressable through ?site=<id> (handled by the page)
// so a site detail view can be refreshed and shared.
// FR-UX-019: the drawer head repeats the same density rules as the list page: the site
// level figures sit in a compact metric grid, and an unknown amount stays a dash.
export function SiteDetailDrawer({ open, site, loading, loadError, onRetry, onClose }: SiteDetailDrawerProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const [tab, setTab] = useState('accounts');

  const siteId = site?.id ?? null;
  useEffect(() => {
    if (open) setTab('accounts');
  }, [open, siteId]);

  const siteState = site ? toggleBusinessState(site.enabled) : null;
  const title = site ? (
    <Space size="small" wrap>
      <Typography.Text strong>{site.name}</Typography.Text>
      <Tag>{site.platform}</Tag>
      {siteState ? (
        <Tag color={businessColor(siteState)}>{businessLabel(siteState)}</Tag>
      ) : null}
    </Space>
  ) : (
    t('site.detail.title')
  );

  // FR-UI-012 / AGENTS §3.1: an absent count or amount is unknown, never zero.
  const metrics = site
    ? [
        {
          key: 'accounts',
          label: t('site.table.accounts'),
          value: formatNumber(site.accounts, locale),
          note: t('site.detail.accountsNote'),
        },
        {
          key: 'balance',
          label: t('site.table.balance'),
          value: formatUsd(site.balance, locale),
          note: t('site.table.balanceHint'),
        },
        {
          key: 'todayCost',
          label: t('site.table.todayCost'),
          value: formatUsd(site.todayCost, locale),
          note: t('site.table.todayCostHint'),
        },
        {
          key: 'baseUrl',
          label: t('site.table.baseUrl'),
          value: site.baseUrl,
          note: t('site.detail.snapshotNote', {
            time: site.snapshotSyncedAt
              ? formatDateTime(site.snapshotSyncedAt, locale, timeZone)
              : DASH,
          }),
        },
      ]
    : [];

  return (
    <Drawer
      open={open}
      width={980}
      title={title}
      onClose={onClose}
      destroyOnHidden
    >
      {loading ? (
        <Skeleton active />
      ) : site ? (
        <>
          <div className="mh-dp-detail-summary">
            {metrics.map((metric) => (
              <div key={metric.key} className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{metric.label}</span>
                <span className="mh-dp-detail-value">{metric.value}</span>
                <span className="mh-dp-detail-note">{metric.note}</span>
              </div>
            ))}
          </div>
          <Tabs
            activeKey={tab}
            onChange={setTab}
            items={[
              {
                key: 'accounts',
                label: t('site.detail.tabs.accounts'),
                children: <AccountsTab site={site} active={open && tab === 'accounts'} />,
              },
              {
                key: 'sync',
                label: t('site.detail.tabs.sync'),
                children: <SyncTab site={site} active={open && tab === 'sync'} />,
              },
            ]}
          />
        </>
      ) : loadError !== undefined ? (
        <ErrorAlert error={loadError} onRetry={onRetry} />
      ) : (
        <Result
          status="warning"
          title={t('site.detail.notFound')}
          extra={<Button onClick={onClose}>{t('common:action.close')}</Button>}
        />
      )}
    </Drawer>
  );
}
