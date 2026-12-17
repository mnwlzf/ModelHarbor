import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { useQuery } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Empty,
  Flex,
  Input,
  List,
  Modal,
  Spin,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { InputRef } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { DASH } from '@/lib/format';

// FR-UX-014: global search covers entity names and IDs only and groups the
// results by site, distribution key, model and request.
export default function GlobalSearch() {
  const { t } = useTranslation('common');
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const inputRef = useRef<InputRef>(null);
  const keyword = query.trim().toLowerCase();
  const numericId = /^\d+$/.test(keyword) ? Number(keyword) : null;

  const sitesQuery = useQuery({
    queryKey: ['global-search', 'sites'],
    queryFn: api.listSites,
    enabled: open,
    staleTime: 60 * 1000,
  });
  const keysQuery = useQuery({
    queryKey: ['global-search', 'keys'],
    queryFn: api.listKeys,
    enabled: open,
    staleTime: 60 * 1000,
  });
  const catalogQuery = useQuery({
    queryKey: ['global-search', 'models'],
    queryFn: api.modelCatalog,
    enabled: open,
    staleTime: 60 * 1000,
  });
  const requestQuery = useQuery({
    queryKey: ['global-search', 'request', numericId],
    queryFn: () => api.requestDetail(numericId as number),
    enabled: open && numericId !== null,
    retry: false,
  });

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== '/' || open) return;
      const target = event.target;
      if (target instanceof HTMLElement && target.closest('input, textarea, select, [contenteditable="true"]')) {
        return;
      }
      event.preventDefault();
      setOpen(true);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const timer = window.setTimeout(() => inputRef.current?.focus(), 0);
    return () => window.clearTimeout(timer);
  }, [open]);

  const sites = useMemo(() => {
    if (!keyword) return [];
    return (sitesQuery.data?.sites ?? [])
      .filter((site) => String(site.id) === keyword || site.name.toLowerCase().includes(keyword))
      .slice(0, 5);
  }, [keyword, sitesQuery.data]);

  const keys = useMemo(() => {
    if (!keyword) return [];
    return (keysQuery.data ?? [])
      .filter(
        (key) =>
          String(key.id) === keyword ||
          key.name.toLowerCase().includes(keyword) ||
          (key.prefix ?? '').toLowerCase().includes(keyword),
      )
      .slice(0, 5);
  }, [keyword, keysQuery.data]);

  const models = useMemo(() => {
    if (!keyword) return [];
    return (catalogQuery.data?.models ?? [])
      .filter((model) => model.name.toLowerCase().includes(keyword))
      .slice(0, 5);
  }, [keyword, catalogQuery.data]);

  const searchQueries = [sitesQuery, keysQuery, catalogQuery];
  const searchError = searchQueries.find((item) => item.isError)?.error ?? null;
  const searching = open && keyword.length > 0 && searchQueries.some((item) => item.isLoading);
  const hasResults = sites.length > 0 || keys.length > 0 || models.length > 0 || requestQuery.data !== undefined;

  const close = () => {
    setOpen(false);
    setQuery('');
  };

  const go = (path: string) => {
    close();
    navigate(path);
  };

  const renderGroup = (
    title: string,
    count: number,
    children: ReactNode,
  ) => {
    if (count === 0) return null;
    return (
      <Flex vertical gap="small">
        <Typography.Title level={5} className="mb-0">
          {title}
        </Typography.Title>
        {children}
      </Flex>
    );
  };

  return (
    <>
      <Tooltip title={`${t('search.trigger')} (/)`}>
        <Button
          type="text"
          className="leading-none"
          icon={<SearchOutlined />}
          onClick={() => setOpen(true)}
          aria-label={t('search.trigger')}
        />
      </Tooltip>
      <Modal
        open={open}
        onCancel={close}
        footer={null}
        title={t('search.title')}
        width="min(680px, 92vw)"
        destroyOnHidden
      >
        <Flex vertical gap="middle">
          <Input
            ref={inputRef}
            allowClear
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={t('search.placeholder')}
            aria-label={t('search.placeholder')}
            prefix={<SearchOutlined />}
          />
          <Typography.Text type="secondary">{t('search.shortcut')}</Typography.Text>

          {searchError ? (
            <Alert type="error" showIcon message={t('state.errorTitle')} description={errorText(searchError)} />
          ) : null}

          {searching ? (
            <Flex align="center" gap="small">
              <Spin size="small" />
              <Typography.Text type="secondary">{t('search.searching')}</Typography.Text>
            </Flex>
          ) : null}

          {keyword.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={t('search.prompt')}
            />
          ) : null}

          {keyword.length > 0 && !searching && !searchError && !hasResults ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={
                <Flex vertical gap="small">
                  <Typography.Text strong>{t('search.noResultsTitle')}</Typography.Text>
                  <Typography.Text type="secondary">{t('search.noResultsDescription')}</Typography.Text>
                  <Flex>
                    <Button onClick={() => setQuery('')}>{t('search.clear')}</Button>
                  </Flex>
                </Flex>
              }
            />
          ) : null}

          {renderGroup(
            t('search.group.sites'),
            sites.length,
            <List
              size="small"
              dataSource={sites}
              rowKey={(site) => site.id}
              renderItem={(site) => (
                <List.Item>
                  <Button type="text" block onClick={() => go(`/upstream?site=${site.id}`)}>
                    <Flex align="center" justify="space-between" className="w-full">
                      <span>{site.name}</span>
                      <Flex align="center" gap="small">
                        <Tag>{site.platform}</Tag>
                        <Typography.Text type="secondary">#{site.id}</Typography.Text>
                      </Flex>
                    </Flex>
                  </Button>
                </List.Item>
              )}
            />,
          )}

          {renderGroup(
            t('search.group.keys'),
            keys.length,
            <List
              size="small"
              dataSource={keys}
              rowKey={(key) => key.id ?? key.name}
              renderItem={(key) => (
                <List.Item>
                  <Button type="text" block onClick={() => go(`/keys?keysQ=${encodeURIComponent(key.name)}`)}>
                    <Flex align="center" justify="space-between" className="w-full">
                      <span>{key.name}</span>
                      <Flex align="center" gap="small">
                        <Typography.Text type="secondary">{key.prefix || DASH}</Typography.Text>
                        {key.id !== undefined ? (
                          <Typography.Text type="secondary">#{key.id}</Typography.Text>
                        ) : null}
                      </Flex>
                    </Flex>
                  </Button>
                </List.Item>
              )}
            />,
          )}

          {renderGroup(
            t('search.group.models'),
            models.length,
            <List
              size="small"
              dataSource={models}
              rowKey={(model) => model.routeId}
              renderItem={(model) => (
                <List.Item>
                  <Button type="text" block onClick={() => go(`/routing?search=${encodeURIComponent(model.name)}`)}>
                    <Flex align="center" justify="space-between" className="w-full">
                      <span>{model.name}</span>
                      <Flex align="center" gap="small">
                        {!model.enabled ? <Tag>{t('search.modelDisabled')}</Tag> : null}
                        <Typography.Text type="secondary">#{model.routeId}</Typography.Text>
                      </Flex>
                    </Flex>
                  </Button>
                </List.Item>
              )}
            />,
          )}

          {renderGroup(
            t('search.group.requests'),
            requestQuery.data ? 1 : 0,
            <List
              size="small"
              dataSource={requestQuery.data ? [requestQuery.data] : []}
              rowKey={(request) => request.id}
              renderItem={(request) => (
                <List.Item>
                  <Button type="text" block onClick={() => go(`/requests?request=${request.id}`)}>
                    <Flex align="center" justify="space-between" className="w-full">
                      <span>{t('search.requestLabel', { id: request.id })}</span>
                      <Typography.Text type="secondary">{request.data.model || DASH}</Typography.Text>
                    </Flex>
                  </Button>
                </List.Item>
              )}
            />,
          )}
        </Flex>
      </Modal>
    </>
  );
}

