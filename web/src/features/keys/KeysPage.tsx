import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Drawer,
  Dropdown,
  Empty,
  Flex,
  Input,
  Row,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { MenuProps, TableColumnsType } from 'antd';
import { MoreOutlined, PlusOutlined, ReloadOutlined, SearchOutlined } from '@ant-design/icons';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { ApiError } from '@/api/client';
import { api } from '@/api/endpoints';
import type { KeyItem, KeyPolicy } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText } from '@/lib/errors';
import { DASH, formatDateTime, formatPercentFloor } from '@/lib/format';
import { businessColor, businessLabel, enumLabel } from '@/lib/status';
import KeyDetail from './KeyDetail';
import KeyEditor from './KeyEditor';
import { SecretModal, TypedConfirmModal } from './KeysModals';
import type { SecretKind } from './KeysModals';
import {
  BudgetSummary,
  ErrorDetail,
  KeyStatusTag,
  ModelScopeSummary,
  RateLimitsText,
  RateWindowText,
  SourceScopeSummary,
} from './parts';
import { formatLocale, keyBusinessState } from './helpers';
import { MetricCard } from '../cost/report-parts';

type KeyRow = KeyItem & { id: number };

// FR-UX-011: batch report is the single feedback level for a batch write.
type BatchReport = {
  enabled: boolean;
  succeeded: number;
  failed: { name: string; reason: string }[];
};

type StatusFilter = 'all' | 'active' | 'disabled' | 'revoked';
type EditorState = { mode: 'create' } | { mode: 'edit'; id: number };
type SecretState = { kind: SecretKind; name: string; secret: string };
type TypedConfirmKind = 'delete' | 'rotate';
type TypedConfirmState = { kind: TypedConfirmKind; key: KeyRow };

const STATUS_FILTERS: StatusFilter[] = ['all', 'active', 'disabled', 'revoked'];
const STATUS_PARAM = 'keysStatus';
const QUERY_PARAM = 'keysQ';
const PAGE_PARAM = 'keysPage';
const LEGACY_STATUS_PARAM = 'status';
const LEGACY_QUERY_PARAM = 'q';
const LEGACY_PAGE_PARAM = 'page';
const PAGE_SIZE = 10;

export default function KeysPage() {
  const { t, i18n } = useTranslation(['keys', 'common']);
  const locale = formatLocale(i18n.language);
  const { timeZone } = useRuntime();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const [detailId, setDetailId] = useState<number | null>(null);
  const [editor, setEditor] = useState<EditorState | null>(null);
  const [saveError, setSaveError] = useState<unknown>(null);
  const [versionConflict, setVersionConflict] = useState(false);
  const [saving, setSaving] = useState(false);
  const [reloadNonce, setReloadNonce] = useState(0);
  const [pendingAction, setPendingAction] = useState<string | null>(null);
  const [secretState, setSecretState] = useState<SecretState | null>(null);
  const [confirmState, setConfirmState] = useState<TypedConfirmState | null>(null);
  const [confirmError, setConfirmError] = useState<unknown>(null);
  const [selectedIds, setSelectedIds] = useState<number[]>([]);
  const [batchPending, setBatchPending] = useState(false);
  const [batchReport, setBatchReport] = useState<BatchReport | null>(null);

  // FR-UI-004: every filter lives in the URL with the page prefix; legacy
  // unprefixed names are still read so old shared links keep working.
  const statusRaw = searchParams.get(STATUS_PARAM) ?? searchParams.get(LEGACY_STATUS_PARAM) ?? 'all';
  const status: StatusFilter = (STATUS_FILTERS as string[]).includes(statusRaw)
    ? (statusRaw as StatusFilter)
    : 'all';
  const q = searchParams.get(QUERY_PARAM) ?? searchParams.get(LEGACY_QUERY_PARAM) ?? '';
  const pageRaw = Number.parseInt(
    searchParams.get(PAGE_PARAM) ?? searchParams.get(LEGACY_PAGE_PARAM) ?? '1',
    10,
  );
  const page = Number.isFinite(pageRaw) && pageRaw > 0 ? pageRaw : 1;

  const setParams = useCallback(
    (changes: Record<string, string | null>, resetPage = false) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          for (const [name, value] of Object.entries(changes)) {
            if (value === null || value === '') next.delete(name);
            else next.set(name, value);
          }
          next.delete(LEGACY_STATUS_PARAM);
          next.delete(LEGACY_QUERY_PARAM);
          next.delete(LEGACY_PAGE_PARAM);
          if (resetPage) next.delete(PAGE_PARAM);
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const changeStatus = (value: StatusFilter) => {
    setParams({ [STATUS_PARAM]: value === 'all' ? null : value }, true);
  };
  const changeQuery = (value: string) => {
    setParams({ [QUERY_PARAM]: value }, true);
  };
  const changePage = (value: number) => {
    setParams({ [PAGE_PARAM]: value <= 1 ? null : String(value) });
  };
  const clearFilters = () => {
    setParams({ [STATUS_PARAM]: null, [QUERY_PARAM]: null, [PAGE_PARAM]: null }, true);
  };

  const keysQuery = useQuery({ queryKey: ['keys', 'list'], queryFn: api.listKeys });
  const catalogQuery = useQuery({
    queryKey: ['keys', 'catalog'],
    queryFn: api.modelCatalog,
    staleTime: 5 * 60 * 1000,
  });
  const sourcesQuery = useQuery({
    queryKey: ['keys', 'sources'],
    queryFn: api.keySources,
    staleTime: 60 * 1000,
  });

  const allKeys = useMemo<KeyRow[]>(
    () => (keysQuery.data ?? []).filter((key): key is KeyRow => typeof key.id === 'number'),
    [keysQuery.data],
  );

  const filteredKeys = useMemo(() => {
    const keyword = q.trim().toLowerCase();
    return allKeys.filter((key) => {
      if (
        keyword &&
        !key.name.toLowerCase().includes(keyword) &&
        !(key.prefix ?? '').toLowerCase().includes(keyword)
      ) {
        return false;
      }
      const state = keyBusinessState(key);
      if (status === 'active') return state === 'available';
      if (status === 'disabled') return state === 'disabled' && !key.revoked;
      if (status === 'revoked') return key.revoked === true;
      return true;
    });
  }, [allKeys, q, status]);

  const counts = useMemo(() => {
    let active = 0;
    let disabled = 0;
    let revoked = 0;
    for (const key of allKeys) {
      if (key.revoked) {
        revoked += 1;
        continue;
      }
      if (keyBusinessState(key) === 'available') active += 1;
      else disabled += 1;
    }
    return { total: allKeys.length, active, disabled, revoked };
  }, [allKeys]);

  const totalPages = Math.max(1, Math.ceil(filteredKeys.length / PAGE_SIZE));
  const safePage = Math.min(page, totalPages);
  const hasActiveFilters = status !== 'all' || q.trim() !== '';
  const statsReady = keysQuery.data !== undefined;
  const detailRow = detailId === null ? null : allKeys.find((key) => key.id === detailId) ?? null;

  // FR-UI-004: a shared URL must describe the page that is actually shown.
  useEffect(() => {
    if (page !== safePage) changePage(safePage);
  }, [page, safePage]);

  // Selection survives paging and refetches, but never points at a deleted key.
  useEffect(() => {
    setSelectedIds((previous) => {
      const live = previous.filter((id) => allKeys.some((key) => key.id === id));
      return live.length === previous.length ? previous : live;
    });
  }, [allKeys]);

  const selectedKeys = allKeys.filter((key) => selectedIds.includes(key.id));
  const pagedKeys = filteredKeys.slice((safePage - 1) * PAGE_SIZE, safePage * PAGE_SIZE);
  const selectedOffPage = selectedKeys.filter((key) => !pagedKeys.some((row) => row.id === key.id))
    .length;

  // FR-UX-011: batch writes replay the single-key PATCH one by one, so each key
  // reports its own outcome; nothing is aggregated on the server.
  const runBatch = async (enabled: boolean, targets: KeyRow[]) => {
    if (targets.length === 0 || batchPending) return;
    setBatchPending(true);
    setBatchReport(null);
    const failed: { name: string; reason: string }[] = [];
    let succeeded = 0;
    for (const key of targets) {
      try {
        await api.patchKey(key.id, { enabled });
        succeeded += 1;
      } catch (error) {
        failed.push({ name: key.name, reason: errorText(error) });
      }
    }
    await queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
    setBatchReport({ enabled, succeeded, failed });
    setSelectedIds([]);
    setBatchPending(false);
  };

  const confirmBatchDisable = () => {
    if (selectedKeys.length === 0) return;
    modal.confirm({
      title: t('list.batch.disableTitle', { count: selectedKeys.length }),
      content: t('list.batch.disableContent', { count: selectedKeys.length }),
      okText: t('common:action.disable'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => runBatch(false, selectedKeys),
    });
  };

  const editingId = editor?.mode === 'edit' ? editor.id : null;
  const editQuery = useQuery({
    queryKey: ['keys', 'detail', editingId ?? 0],
    queryFn: () => api.getKey(editingId ?? 0),
    enabled: editingId !== null,
    staleTime: 0,
  });
  const editingKey = editingId !== null ? editQuery.data?.key : undefined;
  const editLoadError = editQuery.isError && !editingKey ? editQuery.error : null;

  const resetEditorState = () => {
    setSaveError(null);
    setVersionConflict(false);
  };

  const openCreate = () => {
    resetEditorState();
    setEditor({ mode: 'create' });
  };

  const openEdit = (key: KeyRow) => {
    resetEditorState();
    setDetailId(null);
    // Force the edit drawer to start from GET /downstream-keys/{id}, not a
    // cached list item; PUT must carry the version returned by that GET.
    queryClient.removeQueries({ queryKey: ['keys', 'detail', key.id] });
    setEditor({ mode: 'edit', id: key.id });
  };

  const closeEditor = () => {
    if (saving) return;
    setEditor(null);
    resetEditorState();
  };

  const handleSave = async (draft: KeyPolicy) => {
    if (!editor) return;
    setSaving(true);
    setSaveError(null);
    try {
      if (editor.mode === 'edit') {
        const id = editor.id;
        await api.updateKey(id, draft);
        queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
        queryClient.invalidateQueries({ queryKey: ['keys', 'detail', id] });
        setEditor(null);
        setVersionConflict(false);
        message.success(t('common:message.saved'));
      } else {
        const result = await api.createKey(draft);
        queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
        setEditor(null);
        setSecretState({
          kind: 'created',
          name: result.key.name || draft.name,
          secret: result.secret,
        });
      }
    } catch (error) {
      setSaveError(error);
      if (editor.mode === 'edit' && error instanceof ApiError && error.status === 409) {
        setVersionConflict(true);
      }
    } finally {
      setSaving(false);
    }
  };

  const reloadEditingKey = async () => {
    if (editingId === null) return;
    const result = await editQuery.refetch();
    if (result.isError) {
      message.error(errorText(result.error));
      return;
    }
    setVersionConflict(false);
    setSaveError(null);
    setReloadNonce((value) => value + 1);
    message.success(t('common:message.refreshSuccess'));
  };

  const patchKeyState = async (
    key: KeyRow,
    input: { enabled?: boolean; revoke?: boolean },
    successText: string,
  ) => {
    if (pendingAction) return;
    setPendingAction(`patch:${key.id}`);
    try {
      await api.patchKey(key.id, input);
      await queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
      queryClient.invalidateQueries({ queryKey: ['keys', 'detail', key.id] });
      message.success(successText);
    } catch (error) {
      message.error(errorText(error));
    } finally {
      setPendingAction(null);
    }
  };

  const confirmDisable = (key: KeyRow) => {
    modal.confirm({
      title: t('confirm.disable.title'),
      content: t('confirm.disable.content', { name: key.name }),
      okText: t('common:action.disable'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => patchKeyState(key, { enabled: false }, t('messages.disabled')),
    });
  };

  const confirmRevoke = (key: KeyRow) => {
    modal.confirm({
      title: t('confirm.revoke.title'),
      content: (
        <Flex vertical gap="small">
          <Typography.Paragraph>{t('confirm.revoke.content', { name: key.name })}</Typography.Paragraph>
          <Typography.Paragraph>
            {t('confirm.revoke.impact', {
              models: key.visibleModelCount,
              sites: key.sourcesSummary?.sites ?? DASH,
              accounts: key.sourcesSummary?.accounts ?? DASH,
              tokens: key.sourcesSummary?.tokens ?? DASH,
            })}
          </Typography.Paragraph>
        </Flex>
      ),
      okText: t('common:action.revoke'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => patchKeyState(key, { revoke: true }, t('messages.revoked')),
    });
  };

  const toggleEnabled = (key: KeyRow) => {
    if (key.revoked) return;
    if (key.enabled) {
      confirmDisable(key);
      return;
    }
    void patchKeyState(key, { enabled: true }, t('messages.enabled'));
  };

  const handleReveal = async (key: KeyRow) => {
    if (pendingAction) return;
    setPendingAction(`reveal:${key.id}`);
    try {
      const result = await api.revealKeySecret(key.id);
      setSecretState({ kind: 'revealed', name: key.name, secret: result.secret });
    } catch (error) {
      message.error(errorText(error));
    } finally {
      setPendingAction(null);
    }
  };

  const openTypedConfirm = (kind: TypedConfirmKind, key: KeyRow) => {
    setConfirmError(null);
    setConfirmState({ kind, key });
  };

  const closeTypedConfirm = () => {
    if (pendingAction) return;
    setConfirmState(null);
    setConfirmError(null);
  };

  const deleteKey = async (key: KeyRow) => {
    if (pendingAction) return;
    setPendingAction(`delete:${key.id}`);
    setConfirmError(null);
    try {
      await api.deleteKey(key.id);
      await queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
      queryClient.removeQueries({ queryKey: ['keys', 'detail', key.id] });
      queryClient.removeQueries({ queryKey: ['keys', 'preview', key.id] });
      if (detailId === key.id) setDetailId(null);
      setConfirmState(null);
      message.success(t('common:message.deleted'));
    } catch (error) {
      setConfirmError(error);
    } finally {
      setPendingAction(null);
    }
  };

  const rotateKey = async (key: KeyRow) => {
    if (pendingAction) return;
    setPendingAction(`rotate:${key.id}`);
    setConfirmError(null);
    try {
      const result = await api.rotateKey(key.id);
      setConfirmState(null);
      setSecretState({ kind: 'rotated', name: key.name, secret: result.secret });
      queryClient.invalidateQueries({ queryKey: ['keys', 'list'] });
      queryClient.invalidateQueries({ queryKey: ['keys', 'detail', key.id] });
    } catch (error) {
      setConfirmError(error);
    } finally {
      setPendingAction(null);
    }
  };

  const handleTypedConfirm = () => {
    if (!confirmState) return;
    if (confirmState.kind === 'delete') {
      void deleteKey(confirmState.key);
      return;
    }
    void rotateKey(confirmState.key);
  };

  const retryAux = () => {
    if (catalogQuery.isError) void catalogQuery.refetch();
    if (sourcesQuery.isError) void sourcesQuery.refetch();
  };

  const auxDataMissing =
    (catalogQuery.isError && !catalogQuery.data) || (sourcesQuery.isError && !sourcesQuery.data);
  const showTable = keysQuery.data !== undefined || !keysQuery.isError;

  const columns: TableColumnsType<KeyRow> = [
    {
      title: t('table.name'),
      key: 'name',
      width: 220,
      render: (_, key) => (
        <Flex vertical gap={4} className="mh-key-info">
          <Flex align="center" gap={6} wrap="nowrap" className="mh-key-info-head">
            <Typography.Text strong ellipsis={{ tooltip: key.name }} className="mh-key-info-name">
              {key.name}
            </Typography.Text>
            <KeyStatusTag policy={key} />
          </Flex>
          <Flex align="center" gap={8} wrap="wrap">
            {key.prefix ? (
              <Typography.Text code className="mh-key-prefix">{key.prefix}</Typography.Text>
            ) : (
              <Typography.Text type="secondary">{DASH}</Typography.Text>
            )}
            {/* FR-UX-013: ids are copyable so they can be pasted into logs or filters. */}
            <Typography.Text
              type="secondary"
              copyable={{
                text: String(key.id),
                tooltips: [t('common:action.copy'), t('common:action.copied')],
              }}
            >
              {t('common:field.id')} {key.id}
            </Typography.Text>
          </Flex>
        </Flex>
      ),
    },
    {
      title: t('table.scope'),
      key: 'scope',
      width: 350,
      render: (_, key) => (
        <div className="mh-key-scope-grid">
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('detail.modelScope')}:</span>
            <span className="mh-key-scope-value">
              <ModelScopeSummary policy={key} />
            </span>
          </div>
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('detail.sourceScope')}:</span>
            <span className="mh-key-scope-value">
              <SourceScopeSummary policy={key} summary={key.sourcesSummary} />
            </span>
          </div>
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('detail.visibleModels')}:</span>
            <span className="mh-key-scope-value">
              <Tooltip
                title={
                  catalogQuery.data && catalogQuery.data.models.length > 0
                    ? t('list.models.catalogPercent', {
                        percent: formatPercentFloor(
                          key.visibleModelCount,
                          catalogQuery.data.models.length,
                          locale,
                        ),
                      })
                    : undefined
                }
              >
                <span>
                  {t('detail.visibleModelsValue', { count: key.visibleModelCount })}
                </span>
              </Tooltip>
            </span>
          </div>
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('detail.rateWindow')}:</span>
            <span className="mh-key-scope-value">
              <RateWindowText minRate={key.minRate} maxRate={key.maxRate} locale={locale} />
            </span>
          </div>
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('table.limits')}:</span>
            <span className="mh-key-scope-value">
              <RateLimitsText maxRpm={key.maxRpm} maxInflight={key.maxInflight} locale={locale} />
            </span>
          </div>
          <div className="mh-key-scope-item">
            <span className="mh-key-scope-label">{t('detail.strategy')}:</span>
            <span className="mh-key-scope-value">
              {key.strategy ? enumLabel('strategy', key.strategy) : t('detail.followRoute')}
            </span>
          </div>
        </div>
      ),
    },
    {
      title: (
        <Tooltip title={t('list.budget.columnHint')}>
          <span>{t('table.quota')}</span>
        </Tooltip>
      ),
      key: 'quota',
      width: 170,
      render: (_, key) => (
        <Flex vertical gap={4} className="mh-key-quota">
          <BudgetSummary
            budgetMicro={key.budgetMicro}
            maxRequestMicro={key.maxRequestMicro}
            locale={locale}
          />
          <Typography.Text type="secondary" className="mh-key-expiry">
            {key.expiresAt
              ? `${t('detail.expiresAt')}: ${formatDateTime(key.expiresAt, locale, timeZone)}`
              : t('detail.neverExpires')}
          </Typography.Text>
        </Flex>
      ),
    },
    {
      title: t('list.times.lastUsed'),
      key: 'times',
      width: 160,
      render: (_, key) => (
        <Flex vertical gap={4}>
          <Tooltip title={key.lastUsedAt ? undefined : t('list.times.neverUsed')}>
            <Typography.Text>{formatDateTime(key.lastUsedAt, locale, timeZone)}</Typography.Text>
          </Tooltip>
          <Tooltip title={t('list.times.created')}>
            <Typography.Text type="secondary">
              {formatDateTime(key.createdAt, locale, timeZone)}
            </Typography.Text>
          </Tooltip>
        </Flex>
      ),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 180,
      render: (_, key) => {
        const busy = pendingAction !== null;
        // FR-UX-001: keep two direct actions and demote the rest into one menu.
        const menuItems: MenuProps['items'] = [
          {
            key: 'reveal',
            label: t('actions.revealSecret'),
            disabled: busy,
            onClick: () => void handleReveal(key),
          },
        ];
        if (!key.revoked) {
          menuItems.push(
            {
              key: 'toggle',
              label: key.enabled ? t('common:action.disable') : t('common:action.enable'),
              disabled: busy,
              onClick: () => toggleEnabled(key),
            },
            {
              key: 'rotate',
              label: t('common:action.rotate'),
              danger: true,
              disabled: busy,
              onClick: () => openTypedConfirm('rotate', key),
            },
            {
              key: 'revoke',
              label: t('common:action.revoke'),
              danger: true,
              disabled: busy,
              onClick: () => confirmRevoke(key),
            },
          );
        }
        menuItems.push({
          key: 'delete',
          label: t('common:action.delete'),
          danger: true,
          disabled: busy,
          onClick: () => openTypedConfirm('delete', key),
        });
        return (
          <Space size="small">
            <Button
              type="link"
              size="small"
              disabled={busy}
              onClick={() => setDetailId(key.id)}
            >
              {t('common:action.details')}
            </Button>
            <Button type="link" size="small" disabled={busy} onClick={() => openEdit(key)}>
              {t('common:action.edit')}
            </Button>
            <Dropdown menu={{ items: menuItems }} trigger={['click']} disabled={busy}>
              <Button
                type="link"
                size="small"
                icon={<MoreOutlined />}
                aria-label={t('table.moreActions', { name: key.name })}
              >
                {t('table.more')}
              </Button>
            </Dropdown>
          </Space>
        );
      },
    },
  ];

  // FR-UX-008: loading keeps the table header and shows a skeleton body; "no data"
  // and "no match" stay two different states with one executable action each.
  const emptyText =
    keysQuery.isPending && allKeys.length === 0 ? (
      <Skeleton active paragraph={{ rows: 4 }} />
    ) : filteredKeys.length === 0 ? (
      allKeys.length === 0 ? (
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={
            <Flex vertical gap={4}>
              <Typography.Text strong>{t('list.empty.title')}</Typography.Text>
              <Typography.Text type="secondary">{t('list.empty.description')}</Typography.Text>
            </Flex>
          }
        >
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('list.emptyCta')}
          </Button>
        </Empty>
      ) : (
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={
            <Flex vertical gap={4}>
              <Typography.Text strong>{t('list.noMatch.title')}</Typography.Text>
              <Typography.Text type="secondary">{t('list.noMatch.description')}</Typography.Text>
            </Flex>
          }
        >
          <Button onClick={clearFilters}>{t('common:action.clearFilters')}</Button>
        </Empty>
      )
    ) : undefined;

  const editorSharedProps = {
    catalog: catalogQuery.data,
    catalogLoading: catalogQuery.isPending,
    catalogError: catalogQuery.error,
    onCatalogRetry: () => {
      void catalogQuery.refetch();
    },
    sources: sourcesQuery.data,
    sourcesLoading: sourcesQuery.isPending,
    sourcesError: sourcesQuery.error,
    onSourcesRetry: () => {
      void sourcesQuery.refetch();
    },
    saving,
    saveError,
    versionConflict,
    reloading: editQuery.isFetching,
    onReload: () => {
      void reloadEditingKey();
    },
    onSave: handleSave,
  };

  const pageState =
    !statsReady || allKeys.length === 0 ? null : counts.active > 0 ? 'available' : 'disabled';
  const statCards = [
    {
      key: 'total',
      label: t('stats.total'),
      hint: t('stats.totalHint'),
      value: statsReady ? counts.total : DASH,
    },
    {
      key: 'active',
      label: t('stats.active'),
      hint: t('stats.activeHint'),
      value: statsReady ? counts.active : DASH,
    },
    {
      key: 'disabled',
      label: t('stats.disabled'),
      hint: t('stats.disabledHint'),
      value: statsReady ? counts.disabled : DASH,
    },
    {
      key: 'revoked',
      label: t('stats.revoked'),
      hint: t('stats.revokedHint'),
      value: statsReady ? counts.revoked : DASH,
    },
  ];

  return (
    <Flex vertical gap="large">
      <Flex justify="space-between" align="start" gap="middle" wrap>
        <Flex vertical gap="small">
          <Space size="small" align="center">
            <Typography.Title level={2}>{t('common:nav.keys')}</Typography.Title>
            {/* FR-UX-001: the header carries the page-level state next to the title. */}
            {pageState ? (
              <Tag color={businessColor(pageState)}>{businessLabel(pageState)}</Tag>
            ) : null}
          </Space>
          <Typography.Text type="secondary">{t('page.subtitle')}</Typography.Text>
        </Flex>
        <Flex gap="small" wrap>
          <Button
            icon={<ReloadOutlined />}
            loading={keysQuery.isFetching}
            onClick={() => {
              void keysQuery.refetch();
            }}
          >
            {t('common:action.refresh')}
          </Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('page.create')}
          </Button>
        </Flex>
      </Flex>

      <Row gutter={[12, 12]}>
        {statCards.map((card) => (
          <Col key={card.key} xs={12} md={6}>
            <MetricCard
              label={card.label}
              hint={card.hint}
              value={String(card.value)}
              loading={keysQuery.isPending}
            />
          </Col>
        ))}
      </Row>

      <Row gutter={[12, 12]} align="middle">
        <Col xs={24} md={10}>
          <Input
            allowClear
            prefix={<SearchOutlined />}
            value={q}
            onChange={(event) => changeQuery(event.target.value)}
            placeholder={t('filter.searchPlaceholder')}
            aria-label={t('filter.searchLabel')}
          />
        </Col>
        <Col xs={24} md={6}>
          <Select<StatusFilter>
            value={status}
            onChange={changeStatus}
            aria-label={t('filter.statusLabel')}
            options={STATUS_FILTERS.map((value) => ({
              value,
              label:
                value === 'all'
                  ? t('filter.status.all')
                  : value === 'active'
                    ? t('filter.status.active')
                    : value === 'disabled'
                      ? t('filter.status.disabled')
                      : t('filter.status.revoked'),
            }))}
          />
        </Col>
        <Col xs={24} md={8}>
          <Flex justify="flex-end" align="center" gap="small" wrap>
            {keysQuery.data !== undefined ? (
              <Typography.Text type="secondary">
                {t('filter.resultCount', {
                  filtered: filteredKeys.length,
                  total: allKeys.length,
                })}
              </Typography.Text>
            ) : null}
            {hasActiveFilters ? (
              <Button onClick={clearFilters}>{t('common:action.clearFilters')}</Button>
            ) : null}
          </Flex>
        </Col>
      </Row>

      {keysQuery.isError ? (
        <Alert
          type="error"
          showIcon
          message={t('common:state.errorTitle')}
          description={<ErrorDetail error={keysQuery.error} />}
          action={
            <Flex vertical gap="small">
              <Button
                size="small"
                loading={keysQuery.isFetching}
                onClick={() => {
                  void keysQuery.refetch();
                }}
              >
                {t('common:action.retry')}
              </Button>
              {/* FR-UX-008: an error state also says where to look next. */}
              <Button size="small" onClick={() => navigate('/requests')}>
                {t('page.error.troubleshoot')}
              </Button>
            </Flex>
          }
        />
      ) : null}

      {auxDataMissing ? (
        <Alert
          type="warning"
          showIcon
          message={t('page.auxWarning')}
          description={t('page.auxWarningDescription')}
          action={
            <Button size="small" onClick={retryAux}>
              {t('common:action.retry')}
            </Button>
          }
        />
      ) : null}

      {showTable ? (
        <>
          {selectedKeys.length > 0 ? (
            <Card size="small">
              <Flex justify="space-between" align="center" wrap gap="small">
                <Flex vertical gap={2}>
                  <Typography.Text strong>
                    {t('list.batch.selected', { count: selectedKeys.length })}
                  </Typography.Text>
                  {selectedOffPage > 0 ? (
                    <Typography.Text type="secondary">
                      {t('list.batch.otherPages', { count: selectedOffPage })}
                    </Typography.Text>
                  ) : null}
                </Flex>
                <Space wrap>
                  <Button
                    loading={batchPending}
                    onClick={() => void runBatch(true, selectedKeys)}
                  >
                    {t('common:action.enable')}
                  </Button>
                  <Button danger loading={batchPending} onClick={confirmBatchDisable}>
                    {t('common:action.disable')}
                  </Button>
                  <Button disabled={batchPending} onClick={() => setSelectedIds([])}>
                    {t('list.batch.clear')}
                  </Button>
                </Space>
              </Flex>
            </Card>
          ) : null}

          {batchReport ? (
            <Alert
              type={batchReport.failed.length > 0 ? 'warning' : 'success'}
              showIcon
              closable
              onClose={() => setBatchReport(null)}
              message={t('list.batch.resultTitle')}
              description={
                <Flex vertical gap={2}>
                  <Typography.Text>
                    {t('list.batch.resultSummary', {
                      succeeded: batchReport.succeeded,
                      failed: batchReport.failed.length,
                    })}
                  </Typography.Text>
                  {batchReport.failed.map((item, index) => (
                    <Typography.Text key={`${item.name}-${index}`}>
                      {t('list.batch.resultItem', { name: item.name, reason: item.reason })}
                    </Typography.Text>
                  ))}
                </Flex>
              }
            />
          ) : null}

          <div className="mh-keys-table-panel">
            <Table<KeyRow>
              className="mh-keys-table"
              rowKey="id"
              size="small"
              tableLayout="fixed"
              columns={columns}
              dataSource={filteredKeys}
              loading={keysQuery.isFetching && keysQuery.data !== undefined}
              sticky
              scroll={{ x: 1124 }}
              locale={{ emptyText }}
              rowClassName={(key) =>
                `mh-keys-row${selectedIds.includes(key.id) ? ' is-checked' : ''}${
                  detailId === key.id ? ' is-detail' : ''
                }`
              }
              onRow={(key) => ({
                tabIndex: 0,
                role: 'button',
                'aria-label': t('table.openDetail', { name: key.name }),
                onClick: (event) => {
                  const target = event.target as HTMLElement | null;
                  if (target?.closest('button, a, input, label, [role="menuitem"]')) return;
                  setDetailId(key.id);
                },
                onKeyDown: (event) => {
                  if (event.target !== event.currentTarget) return;
                  if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    setDetailId(key.id);
                  }
                },
              })}
              rowSelection={{
                selectedRowKeys: selectedIds,
                columnWidth: 44,
                onChange: (keys) => setSelectedIds(keys.map((key) => Number(key))),
                getCheckboxProps: (key) => ({
                  title: t('list.batch.selectRow', { name: key.name }),
                }),
                renderCell: (_value, _record, _index, node) => (
                  <span
                    className="mh-keys-select-cell"
                    onClick={(event) => event.stopPropagation()}
                  >
                    {node}
                  </span>
                ),
              }}
              pagination={
                filteredKeys.length > 0
                  ? {
                      current: safePage,
                      pageSize: PAGE_SIZE,
                      total: filteredKeys.length,
                      showSizeChanger: false,
                      showTotal: (total) => t('common:table.total', { total }),
                      onChange: (next) => changePage(next),
                    }
                  : false
              }
            />
          </div>
          <Typography.Text type="secondary">{t('list.clientPageHint')}</Typography.Text>
        </>
      ) : null}

      <Drawer
        title={detailRow ? t('detail.title', { name: detailRow.name }) : t('detail.titleFallback')}
        open={detailId !== null}
        onClose={() => setDetailId(null)}
        width={820}
        destroyOnHidden
        extra={
          detailRow ? (
            <Space>
              <Button
                loading={pendingAction === `reveal:${detailRow.id}`}
                disabled={pendingAction !== null}
                onClick={() => void handleReveal(detailRow)}
              >
                {t('actions.revealSecret')}
              </Button>
              <Button disabled={pendingAction !== null} onClick={() => openEdit(detailRow)}>
                {t('common:action.edit')}
              </Button>
            </Space>
          ) : undefined
        }
      >
        {detailRow ? (
          <KeyDetail
            row={detailRow}
            sources={sourcesQuery.data}
            sourcesLoading={sourcesQuery.isPending}
            sourcesError={sourcesQuery.error}
            onSourcesRetry={() => {
              void sourcesQuery.refetch();
            }}
          />
        ) : (
          <Skeleton active paragraph={{ rows: 6 }} />
        )}
      </Drawer>

      <Drawer
        title={editor?.mode === 'edit' ? t('editor.titleEdit') : t('editor.titleCreate')}
        open={editor !== null}
        onClose={closeEditor}
        width={920}
        destroyOnHidden
        maskClosable={!saving}
        closable={!saving}
        keyboard={!saving}
      >
        {editor?.mode === 'create' ? <KeyEditor {...editorSharedProps} initial={null} /> : null}
        {editor?.mode === 'edit' ? (
          editQuery.isPending && !editingKey ? (
            <Skeleton active paragraph={{ rows: 10 }} />
          ) : editLoadError ? (
            <Alert
              type="error"
              showIcon
              message={t('common:state.errorTitle')}
              description={<ErrorDetail error={editLoadError} />}
              action={
                <Button
                  size="small"
                  loading={editQuery.isFetching}
                  onClick={() => {
                    void editQuery.refetch();
                  }}
                >
                  {t('common:action.retry')}
                </Button>
              }
            />
          ) : editingKey ? (
            <KeyEditor
              key={`${editingKey.id ?? editingId}:${editingKey.version ?? 0}:${reloadNonce}`}
              {...editorSharedProps}
              initial={editingKey}
            />
          ) : (
            <Skeleton active paragraph={{ rows: 10 }} />
          )
        ) : null}
      </Drawer>

      {secretState ? (
        <SecretModal
          kind={secretState.kind}
          name={secretState.name}
          secret={secretState.secret}
          onClose={() => setSecretState(null)}
        />
      ) : null}

      <TypedConfirmModal
        open={confirmState !== null}
        title={
          confirmState
            ? confirmState.kind === 'delete'
              ? t('confirm.delete.title')
              : t('confirm.rotate.title')
            : ''
        }
        name={confirmState?.key.name ?? ''}
        confirmLabel={
          confirmState
            ? confirmState.kind === 'delete'
              ? t('common:action.delete')
              : t('common:action.rotate')
            : ''
        }
        pending={pendingAction !== null}
        error={confirmError}
        onConfirm={handleTypedConfirm}
        onCancel={closeTypedConfirm}
      >
        {confirmState ? (
          confirmState.kind === 'delete' ? (
            <Flex vertical gap="small">
              <Alert type="warning" showIcon message={t('confirm.delete.irreversible')} />
              <Typography.Paragraph>
                {t('confirm.delete.impact', {
                  name: confirmState.key.name,
                  models: confirmState.key.visibleModelCount,
                  sites: confirmState.key.sourcesSummary?.sites ?? DASH,
                  accounts: confirmState.key.sourcesSummary?.accounts ?? DASH,
                  tokens: confirmState.key.sourcesSummary?.tokens ?? DASH,
                })}
              </Typography.Paragraph>
              <Typography.Text type="secondary">{t('confirm.delete.history')}</Typography.Text>
            </Flex>
          ) : (
            <Flex vertical gap="small">
              <Alert type="warning" showIcon message={t('confirm.rotate.irreversible')} />
              <Typography.Paragraph>
                {t('confirm.rotate.impact', { name: confirmState.key.name })}
              </Typography.Paragraph>
            </Flex>
          )
        ) : null}
      </TypedConfirmModal>
    </Flex>
  );
}
