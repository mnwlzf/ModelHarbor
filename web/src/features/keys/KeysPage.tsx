import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import {
  Alert,
  App,
  Button,
  Drawer,
  Dropdown,
  Empty,
  Flex,
  Input,
  InputNumber,
  Popover,
  Select,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { MenuProps, TableColumnsType } from 'antd';
import {
  CopyOutlined,
  DeleteOutlined,
  EyeOutlined,
  InfoCircleOutlined,
  MoreOutlined,
  PlusOutlined,
  ReloadOutlined,
  SearchOutlined,
} from '@ant-design/icons';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { ApiError } from '@/api/client';
import { api } from '@/api/endpoints';
import type { KeyItem, KeyPolicy } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { PageToolbar } from '@/app/page-toolbar';
import { useColumnSettings } from '@/components/useColumnSettings';
import { errorText } from '@/lib/errors';
import {
  DASH,
  formatDateTime,
  formatMicro,
  formatNumber,
  formatPercentFloor,
  formatRate,
} from '@/lib/format';
import { businessColor, businessLabel } from '@/lib/status';
import KeyDetail from './KeyDetail';
import KeyEditor from './KeyEditor';
import { SecretModal, TypedConfirmModal } from './KeysModals';
import type { SecretKind } from './KeysModals';
import { ErrorDetail, KeyStatusTag } from './parts';
import { ConclusionBand } from '../cost/report-parts';
import {
  formatLocale,
  keyBusinessState,
  keyStatusDetail,
  scopeOf,
  type KeyStatusDetail,
} from './helpers';
import {
  buildSourceNameIndex,
  clampPage,
  hasKeyLimits,
  isSourceLimited,
  keySearchText,
  pageRange,
  sourceNamesOf,
} from './key-row';

type KeyRow = KeyItem & { id: number };

type StatusFilter = 'all' | 'active' | 'disabled' | 'limited' | 'revoked';
type EditorState = { mode: 'create' } | { mode: 'edit'; id: number };
type SecretState = { kind: SecretKind; name: string; secret: string };
type TypedConfirmKind = 'delete' | 'rotate';
type TypedConfirmState = { kind: TypedConfirmKind; key: KeyRow };

const STATUS_FILTERS: StatusFilter[] = ['all', 'active', 'disabled', 'limited', 'revoked'];
const STATUS_PARAM = 'keysStatus';
const QUERY_PARAM = 'keysQ';
const PAGE_PARAM = 'keysPage';
const PAGE_SIZE_PARAM = 'keysPageSize';
const LEGACY_STATUS_PARAM = 'status';
const LEGACY_QUERY_PARAM = 'q';
const LEGACY_PAGE_PARAM = 'page';
const PAGE_SIZES = [10, 20, 50] as const;
const DEFAULT_PAGE_SIZE = 20;

// FR-UX-019: the status is never carried by colour alone — the dot only repeats the
// business state that the tag text already states.
function statusDotClass(detail: KeyStatusDetail): string {
  switch (detail) {
    case 'available':
      return 'mh-dp-dot is-success';
    case 'expired':
      return 'mh-dp-dot is-warning';
    case 'revoked':
      return 'mh-dp-dot is-error';
    default:
      return 'mh-dp-dot is-default';
  }
}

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
  const [jumpDraft, setJumpDraft] = useState('');

  // FR-UX-019: the table body is the only scroll container of this page. Its height is
  // measured from the flex box that owns the remaining vertical space, so the stat bar
  // above and the pagination footer below never leave the viewport.
  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    const container = tableScrollRef.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setTableBodyHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, []);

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
  const pageSizeRaw = Number.parseInt(
    searchParams.get(PAGE_SIZE_PARAM) ?? String(DEFAULT_PAGE_SIZE),
    10,
  );
  const pageSize = (PAGE_SIZES as readonly number[]).includes(pageSizeRaw)
    ? pageSizeRaw
    : DEFAULT_PAGE_SIZE;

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
  const changePageSize = (value: number) => {
    setParams({ [PAGE_SIZE_PARAM]: value === DEFAULT_PAGE_SIZE ? null : String(value) }, true);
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

  const sourceNameIndex = useMemo(() => buildSourceNameIndex(sourcesQuery.data), [sourcesQuery.data]);
  const sourceNamesById = useMemo(() => {
    const names = new Map<number, string[]>();
    for (const key of allKeys) names.set(key.id, sourceNamesOf(key, sourceNameIndex));
    return names;
  }, [allKeys, sourceNameIndex]);

  const filteredKeys = useMemo(() => {
    const keyword = q.trim().toLowerCase();
    return allKeys.filter((key) => {
      if (keyword && !keySearchText(key, sourceNamesById.get(key.id) ?? []).includes(keyword)) {
        return false;
      }
      const state = keyBusinessState(key);
      if (status === 'active') return state === 'available';
      if (status === 'disabled') return state === 'disabled' && !key.revoked;
      if (status === 'limited') return hasKeyLimits(key);
      if (status === 'revoked') return key.revoked === true;
      return true;
    });
  }, [allKeys, q, status, sourceNamesById]);

  const counts = useMemo(() => {
    let active = 0;
    let disabled = 0;
    let revoked = 0;
    let limited = 0;
    for (const key of allKeys) {
      if (hasKeyLimits(key)) limited += 1;
      if (key.revoked) {
        revoked += 1;
        continue;
      }
      if (keyBusinessState(key) === 'available') active += 1;
      else disabled += 1;
    }
    return { total: allKeys.length, active, disabled, revoked, limited };
  }, [allKeys]);

  const totalPages = Math.max(1, Math.ceil(filteredKeys.length / pageSize));
  const safePage = clampPage(page, totalPages);
  const statsReady = keysQuery.data !== undefined;
  const detailRow = detailId === null ? null : allKeys.find((key) => key.id === detailId) ?? null;

  // FR-UI-004: a shared URL must describe the page that is actually shown.
  useEffect(() => {
    if (page !== safePage) changePage(safePage);
  }, [page, safePage]);

  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize]);

  const pagedKeys = filteredKeys.slice((safePage - 1) * pageSize, safePage * pageSize);
  const { start: rangeStart, end: rangeEnd } = pageRange(filteredKeys.length, safePage, pageSize);
  const goToPage = (target: number) => changePage(clampPage(target, totalPages));
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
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

  // FR-DK-005: the plaintext is fetched for this one action only and never cached.
  const copySecret = async (key: KeyRow) => {
    if (pendingAction) return;
    setPendingAction(`copy:${key.id}`);
    try {
      const result = await api.revealKeySecret(key.id);
      try {
        await navigator.clipboard.writeText(result.secret);
        message.success(t('common:action.copied'));
      } catch {
        message.error(t('secret.copyFailed'));
      }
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

  const listFormatter = useMemo(() => {
    try {
      return new Intl.ListFormat(locale, { style: 'short', type: 'unit' });
    } catch {
      return null;
    }
  }, [locale]);

  const modelScopeText = (key: KeyRow): string => {
    const scope = scopeOf(key);
    if (scope.mode === 'all') {
      return scope.exclude.length > 0
        ? t('list.models.allWithExclude', { count: scope.exclude.length })
        : t('list.models.all');
    }
    return scope.exclude.length > 0
      ? t('list.models.allowWithExclude', {
          allow: scope.allow.length,
          exclude: scope.exclude.length,
        })
      : t('list.models.allow', { count: scope.allow.length });
  };

  const sourceScopeText = (key: KeyRow): string => {
    if (!isSourceLimited(key)) return t('list.sources.unrestricted');
    const names = sourceNamesById.get(key.id) ?? [];
    if (names.length === 0) {
      return t('list.sources.summary', {
        sites: key.sourcesSummary?.sites ?? DASH,
        accounts: key.sourcesSummary?.accounts ?? DASH,
        tokens: key.sourcesSummary?.tokens ?? DASH,
      });
    }
    return listFormatter ? listFormatter.format(names) : names.join(', ');
  };

  // FR-UI-014: one line that answers "which sources, which models, how many visible".
  const scopeLine = (key: KeyRow): string =>
    [
      sourceScopeText(key),
      modelScopeText(key),
      t('list.models.visible', { count: key.visibleModelCount }),
    ].join(' · ');

  const catalogPercentText = (key: KeyRow): string | undefined =>
    catalogQuery.data && catalogQuery.data.models.length > 0
      ? t('list.models.catalogPercent', {
          percent: formatPercentFloor(
            key.visibleModelCount,
            catalogQuery.data.models.length,
            locale,
          ),
        })
      : undefined;

  const rateWindowText = (key: KeyRow): string => {
    const hasMin = key.minRate !== null && key.minRate !== undefined;
    const hasMax = key.maxRate !== null && key.maxRate !== undefined;
    if (!hasMin && !hasMax) return t('list.limits.rateAny');
    return t('list.limits.rateWindow', {
      min: formatRate(key.minRate, locale),
      max: formatRate(key.maxRate, locale),
    });
  };

  const statusDetailText = (detail: ReturnType<typeof keyStatusDetail>): string => {
    switch (detail) {
      case 'revoked':
        return t('status.detail.revoked');
      case 'expired':
        return t('status.detail.expired');
      case 'disabled':
        return t('status.detail.disabled');
      default:
        return t('status.detail.available');
    }
  };

  // FR-UI-014: the reference column set — name and scope, key, concurrency, usage
  // limit, created, enabled switch and actions. Only the density changes here.
  const columns: TableColumnsType<KeyRow> = [
    {
      title: t('table.nameScope'),
      key: 'name',
      width: 234,
      render: (_, key) => {
        const scope = scopeLine(key);
        const percent = catalogPercentText(key);
        const detail = keyStatusDetail(key);
        return (
          <Flex vertical gap={2} className="mh-key-info">
            <Flex align="center" gap={6} wrap="nowrap" className="mh-key-info-head">
              <Tooltip title={`${key.name} · ${t('common:field.id')} ${key.id}`}>
                <Typography.Text strong className="mh-key-info-name">
                  {key.name}
                </Typography.Text>
              </Tooltip>
              <span className="mh-dp-status">
                <span className={statusDotClass(detail)} aria-hidden="true" />
                <KeyStatusTag policy={key} />
              </span>
            </Flex>
            <Tooltip
              title={
                <>
                  <div>{scope}</div>
                  {percent ? <div>{percent}</div> : null}
                </>
              }
            >
              <span className="mh-key-scope-line">
                <i className="mh-key-dot" aria-hidden="true" />
                <span className="mh-key-scope-text">{scope}</span>
              </span>
            </Tooltip>
          </Flex>
        );
      },
    },
    {
      title: t('table.secret'),
      key: 'secret',
      width: 160,
      render: (_, key) => (
        <Flex align="center" gap={2} className="mh-key-secret">
          {key.prefix ? (
            <Typography.Text code className="mh-key-prefix" title={key.prefix}>
              {`${key.prefix}…`}
            </Typography.Text>
          ) : (
            <Typography.Text type="secondary">{DASH}</Typography.Text>
          )}
          <Tooltip title={t('actions.revealSecret')}>
            <Button
              type="text"
              size="small"
              icon={<EyeOutlined />}
              loading={pendingAction === `reveal:${key.id}`}
              disabled={pendingAction !== null}
              aria-label={t('actions.revealSecret')}
              onClick={() => void handleReveal(key)}
            />
          </Tooltip>
          <Tooltip title={t('actions.copySecret')}>
            <Button
              type="text"
              size="small"
              icon={<CopyOutlined />}
              loading={pendingAction === `copy:${key.id}`}
              disabled={pendingAction !== null}
              aria-label={t('actions.copySecret')}
              onClick={() => void copySecret(key)}
            />
          </Tooltip>
        </Flex>
      ),
    },
    {
      title: t('table.concurrency'),
      key: 'concurrency',
      width: 100,
      render: (_, key) => (
        <Tooltip title={`${t('detail.rateWindow')}: ${rateWindowText(key)}`}>
          <div className="mh-dp-numeric">
            <span>
              {key.maxInflight === 0
                ? t('list.limits.unlimited')
                : t('list.limits.concurrency', { value: formatNumber(key.maxInflight, locale) })}
            </span>
            <span className="mh-dp-secondary">
              {t('list.limits.rpm', {
                value:
                  key.maxRpm === 0
                    ? t('list.limits.unlimited')
                    : formatNumber(key.maxRpm, locale),
              })}
            </span>
          </div>
        </Tooltip>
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
        <div className="mh-dp-numeric">
          <span>
            {key.budgetMicro === null || key.budgetMicro === undefined
              ? t('list.budget.unlimited')
              : t('list.budget.budget', { value: formatMicro(key.budgetMicro, locale) })}
          </span>
          {/* FR-UX-013: the list API returns no usage, so unknown stays — and never 0. */}
          <Tooltip title={t('list.budget.usedHint')}>
            <span className="mh-dp-secondary">
              {t('list.budget.maxRequest', { value: formatMicro(key.maxRequestMicro, locale) })}
              {' · '}
              {t('list.budget.used')} {DASH}
            </span>
          </Tooltip>
        </div>
      ),
    },
    {
      title: t('table.createdAt'),
      key: 'createdAt',
      width: 160,
      render: (_, key) => (
        <Flex vertical gap={2}>
          <time className="mh-dp-time" dateTime={key.createdAt}>
            {formatDateTime(key.createdAt, locale, timeZone)}
          </time>
          <Tooltip title={t('list.times.lastUsed')}>
            <span className="mh-dp-secondary">
              {key.lastUsedAt
                ? formatDateTime(key.lastUsedAt, locale, timeZone)
                : t('detail.neverUsed')}
            </span>
          </Tooltip>
        </Flex>
      ),
    },
    {
      title: t('table.enabled'),
      key: 'enabled',
      width: 64,
      render: (_, key) => {
        const busy = pendingAction !== null;
        return (
          <Tooltip title={statusDetailText(keyStatusDetail(key))}>
            <Switch
              size="small"
              checked={key.enabled && !key.revoked}
              disabled={busy || key.revoked}
              loading={pendingAction === `patch:${key.id}`}
              aria-label={t('table.toggleEnabled', { name: key.name })}
              onChange={() => toggleEnabled(key)}
            />
          </Tooltip>
        );
      },
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 230,
      render: (_, key) => {
        const busy = pendingAction !== null;
        // FR-UX-001: keep direct actions visible and demote the rest into one menu.
        const menuItems: MenuProps['items'] = [];
        if (!key.revoked) {
          menuItems.push(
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
        return (
          <Space size={4}>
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
            {menuItems.length > 0 ? (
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
            ) : null}
            <Tooltip title={t('common:action.delete')}>
              <Button
                type="text"
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={busy}
                aria-label={t('table.deleteKey', { name: key.name })}
                onClick={() => openTypedConfirm('delete', key)}
              />
            </Tooltip>
          </Space>
        );
      },
    },
  ];

  // FR-UX-013: the column picker keeps its choice in this browser only.
  const keyColumns = useColumnSettings<KeyRow>('keys', columns);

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
          <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreate}>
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
          <Button size="small" onClick={clearFilters}>{t('common:action.clearFilters')}</Button>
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

  const statusOptions: Array<{ value: StatusFilter; label: string; count: number }> = [
    { value: 'all', label: t('filter.status.all'), count: counts.total },
    { value: 'active', label: t('filter.status.active'), count: counts.active },
    { value: 'disabled', label: t('filter.status.disabled'), count: counts.disabled },
    { value: 'limited', label: t('filter.status.limited'), count: counts.limited },
    { value: 'revoked', label: t('filter.status.revoked'), count: counts.revoked },
  ];

  const statusLabel =
    statusOptions.find((option) => option.value === status)?.label ?? t('filter.status.all');

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (status !== 'all') {
    filterTags.push({
      key: 'status',
      label: `${t('common:field.status')}: ${statusLabel}`,
      onClose: () => changeStatus('all'),
    });
  }
  if (q.trim() !== '') {
    filterTags.push({
      key: 'query',
      label: `${t('filter.searchLabel')}: ${q.trim()}`,
      onClose: () => changeQuery(''),
    });
  }
  const hasActiveFilters = filterTags.length > 0;

  const resultCountLabel =
    keysQuery.data === undefined
      ? DASH
      : t('filter.resultCount', {
          filtered: formatNumber(filteredKeys.length, locale),
          total: formatNumber(allKeys.length, locale),
        });

  const pageState =
    !statsReady || allKeys.length === 0 ? null : counts.active > 0 ? 'available' : 'disabled';

  const rulesContent = (
    <ul>
      <li>{t('footer.ruleStatus')}</li>
      <li>{t('footer.ruleSecret')}</li>
      <li>{t('footer.ruleExpiry')}</li>
    </ul>
  );

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      {/* FR-UX-001: the shell breadcrumb already names the page, so the content area starts
          with the filters; the page state tag lives in the shell utility bar. */}
      <PageToolbar>
        {pageState ? (
          <Tag color={businessColor(pageState)}>{businessLabel(pageState)}</Tag>
        ) : null}
      </PageToolbar>

      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Input
            allowClear
            size="small"
            className="w-56"
            prefix={<SearchOutlined />}
            value={q}
            onChange={(event) => changeQuery(event.target.value)}
            placeholder={t('filter.searchPlaceholder')}
            aria-label={t('filter.searchLabel')}
          />
          <Select<StatusFilter>
            size="small"
            className="w-32"
            value={status}
            aria-label={t('filter.statusLabel')}
            options={statusOptions.map((option) => ({ value: option.value, label: option.label }))}
            onChange={(value) => changeStatus(value)}
          />
          <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreate}>
            {t('page.create')}
          </Button>
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('list.clientPageHint')}>
              <span className="mh-dp-count-pill">{resultCountLabel}</span>
            </Tooltip>
            {keyColumns.control}
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={keysQuery.isFetching}
              onClick={() => {
                void keysQuery.refetch();
              }}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>

        {filterTags.length > 0 ? (
          <div className="mh-dp-chips">
            <div className="mh-dp-filter-tags">
              {filterTags.map((tag) => (
                <Tag key={tag.key} closable className="mh-dp-filter-tag" onClose={tag.onClose}>
                  {tag.label}
                </Tag>
              ))}
            </div>
            <Button
              type="link"
              size="small"
              disabled={!hasActiveFilters}
              onClick={clearFilters}
            >
              {t('common:action.clearFilters')}
            </Button>
          </div>
        ) : null}

        {keysQuery.isError || auxDataMissing ? (
          <Flex vertical gap="small" className="mh-dp-toolbar-errors">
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
          </Flex>
        ) : null}
      </section>

      {showTable ? (
        <section className="mh-dp-panel">
          {/* DEC-017: the status conclusions are the shared conclusion-card band; the rule
              entry stays in the band header. */}
          <ConclusionBand
            items={statusOptions.map((option) => ({
              key: option.value,
              label: option.label,
              value: statsReady ? formatNumber(option.count, locale) : DASH,
            }))}
            loading={keysQuery.isPending}
            meta={
              <Popover
                trigger="click"
                placement="topRight"
                title={t('footer.rulesTitle')}
                content={rulesContent}
              >
                <Button type="link" size="small" icon={<InfoCircleOutlined />}>
                  {t('footer.rules')}
                </Button>
              </Popover>
            }
          />

          {statsReady ? (
            <div className="mh-dp-quickfilters">
              <div className="mh-dp-quickgroup">
                <span className="mh-dp-quicklabel">{t('filter.statusLabel')}</span>
                {statusOptions.map((option) => (
                  <button
                    key={option.value}
                    type="button"
                    className={`mh-dp-chip${status === option.value ? ' is-active' : ''}`}
                    aria-pressed={status === option.value}
                    onClick={() =>
                      changeStatus(status === option.value && option.value !== 'all' ? 'all' : option.value)
                    }
                  >
                    <span>{option.label}</span>
                    <span className="mh-dp-chip-count">{formatNumber(option.count, locale)}</span>
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          <div className="mh-dp-table-scroll" ref={tableScrollRef}>
            <Table<KeyRow>
              className="mh-dp-table"
              rowKey="id"
              size="small"
              tableLayout="fixed"
              columns={keyColumns.columns}
              dataSource={pagedKeys}
              loading={keysQuery.isFetching && keysQuery.data !== undefined}
              scroll={{ x: 1118, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
              locale={{ emptyText }}
              rowClassName={(key) => `mh-dp-row${detailId === key.id ? ' is-detail' : ''}`}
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
              pagination={false}
            />
          </div>

          <div className="mh-dp-table-footer">
            <span className="mh-dp-table-footer-summary">
              {filteredKeys.length > 0
                ? t('footer.summary', {
                    total: formatNumber(filteredKeys.length, locale),
                    start: formatNumber(rangeStart, locale),
                    end: formatNumber(rangeEnd, locale),
                  })
                : t('footer.empty', { total: formatNumber(0, locale) })}
            </span>
            <div className="mh-dp-table-footer-controls">
              <span className="mh-dp-page-size">
                <span>{t('footer.pageSizePrefix')}</span>
                <Select<number>
                  size="small"
                  className="mh-dp-page-size-select"
                  value={pageSize}
                  aria-label={t('footer.pageSizeAria')}
                  options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                  onChange={(next) => changePageSize(next)}
                />
                <span>{t('footer.pageSizeSuffix')}</span>
              </span>
              <span className="mh-dp-page-jump-wrap">
                <span>{t('footer.jumpPrefix')}</span>
                <InputNumber
                  size="small"
                  controls={false}
                  className="mh-dp-page-jump"
                  min={1}
                  max={totalPages}
                  value={jumpDraft === '' ? null : Number(jumpDraft)}
                  aria-label={t('footer.jumpAria')}
                  onChange={(value) =>
                    setJumpDraft(value === null || value === undefined ? '' : String(value))
                  }
                  onPressEnter={submitJump}
                />
                <span>{t('footer.jumpSuffix')}</span>
              </span>
              <Button
                size="small"
                disabled={safePage <= 1 || filteredKeys.length === 0}
                onClick={() => goToPage(safePage - 1)}
              >
                {t('footer.prev')}
              </Button>
              <Button
                size="small"
                disabled={safePage >= totalPages || filteredKeys.length === 0}
                onClick={() => goToPage(safePage + 1)}
              >
                {t('footer.next')}
              </Button>
              <span className="mh-dp-page-indicator">
                {t('footer.pageIndicator', {
                  page: formatNumber(safePage, locale),
                  pages: formatNumber(totalPages, locale),
                })}
              </span>
            </div>
          </div>
        </section>
      ) : null}

      <details className="mh-dp-notes">
        <summary>{t('footer.authHint')}</summary>
        <ul>
          <li>{t('list.clientPageHint')}</li>
          <li>{t('list.budget.columnHint')}</li>
          <li>{t('list.budget.usedHint')}</li>
          <li>{t('footer.ruleStatus')}</li>
          <li>{t('footer.ruleSecret')}</li>
          <li>{t('footer.ruleExpiry')}</li>
        </ul>
      </details>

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
