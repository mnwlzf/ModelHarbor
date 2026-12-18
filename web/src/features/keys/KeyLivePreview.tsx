import { useEffect, useMemo, useState } from 'react';
import { Card, Empty, Flex, Input, Skeleton, Table, Tabs, Typography } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { KeyPolicy, KeyPreview } from '@/api/types';
import { DASH } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { PreviewErrorAlert, PreviewWarnings } from './parts';

export type PreviewState = { status: 'ready'; result: KeyPreview } | { status: 'error'; error: unknown };

interface Props {
  input: string;
  revision: string;
  busy: boolean;
  submitted: PreviewState | null;
  onRetry: () => void;
}

interface ModelRow {
  model: string;
  reason?: string;
}

export function KeyLivePreview({ input, revision, busy, submitted, onRetry }: Props) {
  const { t } = useTranslation(['keys', 'common']);
  const [attempt, setAttempt] = useState(0);
  const [search, setSearch] = useState('');
  const [tab, setTab] = useState<'visible' | 'hidden'>('visible');
  const [live, setLive] = useState<{ revision: string; attempt: number; state: PreviewState } | null>(null);

  // FR-DK-033: debounce draft changes and discard superseded responses, even
  // if they reach the client after cancellation. No background retries.
  useEffect(() => {
    if (busy || submitted) return;
    setLive(null);
    const controller = new AbortController();
    const publish = (state: PreviewState) => {
      if (!controller.signal.aborted) setLive({ revision, attempt, state });
    };
    const timer = window.setTimeout(() => {
      void api.previewKey(JSON.parse(input) as Partial<KeyPolicy>, controller.signal).then(
        (result) => publish({ status: 'ready', result }),
        (error: unknown) => publish({ status: 'error', error }),
      );
    }, 280);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [input, revision, busy, submitted, attempt]);

  const state = busy ? null : submitted ?? (live?.revision === revision && live.attempt === attempt ? live.state : null);
  const result = state?.status === 'ready' ? state.result : null;
  const rows = useMemo<ModelRow[]>(() => {
    if (!result) return [];
    const keyword = search.trim().toLowerCase();
    const models: ModelRow[] = tab === 'visible' ? result.visible.map((model) => ({ model })) : result.hidden;
    return keyword ? models.filter(({ model }) => model.toLowerCase().includes(keyword)) : models;
  }, [result, search, tab]);

  return (
    <Card size="small" title={t('editor.preview.title')}>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('editor.preview.note')}</Typography.Text>
        <Input
          allowClear
          prefix={<SearchOutlined />}
          value={search}
          onChange={(event) => setSearch(event.target.value)}
          onPressEnter={(event) => event.preventDefault()}
          placeholder={t('editor.preview.search')}
          aria-label={t('editor.preview.search')}
        />
        <Tabs
          size="small"
          activeKey={tab}
          onChange={(key) => setTab(key === 'hidden' ? 'hidden' : 'visible')}
          items={[
            { key: 'visible', label: t('preview.visibleCount', { count: result?.visible.length ?? DASH }) },
            { key: 'hidden', label: t('preview.hiddenCount', { count: result?.hidden.length ?? DASH }) },
          ].map(({ key, label }) => ({
            key,
            label,
            children: key !== tab ? null : (
              <Flex vertical gap="small" aria-busy={!state}>
                {!state ? (
                  <>
                    <Typography.Text type="secondary" role="status">{t('editor.preview.updating')}</Typography.Text>
                    <Skeleton active title={false} paragraph={{ rows: 4 }} />
                  </>
                ) : null}
                {state?.status === 'error' ? (
                  <PreviewErrorAlert error={state.error} onRetry={() => {
                    onRetry();
                    setAttempt((value) => value + 1);
                  }} />
                ) : null}
                {result ? (
                  <Table<ModelRow>
                    key={`${tab}:${search}`}
                    size="small"
                    tableLayout="fixed"
                    rowKey="model"
                    dataSource={rows}
                    columns={[
                      {
                        title: t('preview.table.model'),
                        key: 'model',
                        render: (_, row) => <Typography.Text className="break-all">{row.model}</Typography.Text>,
                      },
                      ...(tab === 'hidden' ? [{
                        title: t('preview.table.reason'),
                        key: 'reason',
                        width: '38%',
                        render: (_: unknown, row: ModelRow) => enumLabel('previewReason', row.reason ?? ''),
                      }] : []),
                    ]}
                    pagination={{ defaultPageSize: 10, hideOnSinglePage: true, showSizeChanger: false, size: 'small' }}
                    locale={{ emptyText: (
                      <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={
                        search.trim() && (tab === 'visible' ? result.visible : result.hidden).length > 0
                          ? t('common:state.noMatchTitle')
                          : t(tab === 'visible' ? 'editor.preview.empty' : 'preview.hiddenEmpty')
                      } />
                    ) }}
                  />
                ) : null}
              </Flex>
            ),
          }))}
        />
        {result && result.warnings.length > 0 ? (
          <Flex vertical gap="small">
            <Typography.Text strong>{t('preview.warningCount', { count: result.warnings.length })}</Typography.Text>
            <PreviewWarnings warnings={result.warnings} />
          </Flex>
        ) : null}
      </Flex>
    </Card>
  );
}
