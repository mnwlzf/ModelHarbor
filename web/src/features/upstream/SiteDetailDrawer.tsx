import { useEffect, useState } from 'react';
import { Button, Drawer, Result, Skeleton, Space, Tabs, Tag, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { Site } from '@/api/types';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { AccountsTab } from './AccountsTab';
import { SyncTab } from './SyncTab';
import { ErrorAlert } from './shared';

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
export function SiteDetailDrawer({ open, site, loading, loadError, onRetry, onClose }: SiteDetailDrawerProps) {
  const { t } = useTranslation(['upstream', 'common']);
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
