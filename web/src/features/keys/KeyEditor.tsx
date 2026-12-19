import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Col,
  Divider,
  Empty,
  Flex,
  Form,
  Grid,
  Input,
  InputNumber,
  Row,
  Select,
  Skeleton,
  Switch,
  Tag,
  Tooltip,
  Tree,
  Typography,
} from 'antd';
import type { TreeDataNode } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { KeyPolicy, KeySources, ModelCatalog, SourceRules } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { formatDateTime, formatRate } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { ErrorDetail } from './parts';
import { KeyLivePreview, type PreviewState } from './KeyLivePreview';
import {
  STRATEGIES,
  buildSourceIndex,
  cleanRules,
  collapseSourceChecked,
  formatLocale,
  isPreviewRejection,
  isValidMicroInput,
  isValidOperatorTimeInput,
  microInputValue,
  normalizeSourceRules,
  parseMicroInput,
  scopeOf,
  selectionOf,
  sourceCheckedKeys,
  wallClockInZone,
  type ScopeValue,
  type SourceKind,
  type SourceSelectionValue,
} from './helpers';

interface EditorFormValues {
  name: string;
  enabled: boolean;
  expiresAt: string;
  strategy: string;
  minRate: number | null;
  maxRate: number | null;
  maxRpm: number | null;
  maxInflight: number | null;
  budgetMicro: string;
  maxRequestMicro: string;
}

interface KeyEditorProps {
  initial: KeyPolicy | null;
  catalog: ModelCatalog | undefined;
  catalogLoading: boolean;
  catalogError: unknown;
  onCatalogRetry: () => void;
  sources: KeySources | undefined;
  sourcesLoading: boolean;
  sourcesError: unknown;
  onSourcesRetry: () => void;
  saving: boolean;
  saveError: unknown;
  versionConflict: boolean;
  reloading: boolean;
  onReload: () => void;
  onSubmittingChange: (pending: boolean) => void;
  onSave: (draft: KeyPolicy) => Promise<void>;
}

// Commas, Chinese commas, enumeration commas, semicolons and newlines only:
// model and source names may contain spaces (docs/03 §6).
const TOKEN_SEPARATORS = [',', '\uff0c', '\u3001', ';', '\uff1b', '\n', '\r'];

function mergeIds(previous: number[], next: number[]): number[] {
  return [...new Set([...previous, ...next])].sort((a, b) => a - b);
}

export default function KeyEditor({
  initial,
  catalog,
  catalogLoading,
  catalogError,
  onCatalogRetry,
  sources,
  sourcesLoading,
  sourcesError,
  onSourcesRetry,
  saving,
  saveError,
  versionConflict,
  reloading,
  onReload,
  onSubmittingChange,
  onSave,
}: KeyEditorProps) {
  const { t, i18n } = useTranslation(['keys', 'common']);
  const { message } = App.useApp();
  const { timeZone } = useRuntime();
  const locale = formatLocale(i18n.language);
  const [form] = Form.useForm<EditorFormValues>();
  const wide = Grid.useBreakpoint().lg === true;
  const previewPanel = useRef<HTMLElement>(null);
  const watchedMinRate = Form.useWatch('minRate', form);
  const watchedMaxRate = Form.useWatch('maxRate', form);
  const minRate = watchedMinRate === undefined ? initial?.minRate : watchedMinRate;
  const maxRate = watchedMaxRate === undefined ? initial?.maxRate : watchedMaxRate;

  const [scope, setScope] = useState<ScopeValue>(() => scopeOf(initial));
  const [source, setSource] = useState<SourceSelectionValue>(() => selectionOf(initial));
  const [catalogSearch, setCatalogSearch] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [submitPreview, setSubmitPreview] = useState<PreviewState | null>(null);
  const submitLock = useRef(false);
  const busy = saving || submitting;

  const editing = initial !== null;
  const revoked = initial?.revoked === true;

  const sourceIndex = useMemo(() => buildSourceIndex(sources), [sources]);
  const sourceExpandAll = useMemo(() => {
    const sites = sources?.sites ?? [];
    let accounts = 0;
    let tokens = 0;
    for (const site of sites) {
      accounts += site.accounts?.length ?? 0;
      for (const account of site.accounts ?? []) tokens += account.tokens?.length ?? 0;
    }
    return tokens <= 120 && sites.length + accounts <= 60;
  }, [sources]);

  const sourceTreeData = useMemo<TreeDataNode[]>(() => {
    if (!sources) return [];
    return sources.sites.map((site) => ({
      key: `site:${site.id}`,
      title: (
        <Flex align="center" gap="small" wrap>
          <Typography.Text strong>{site.name}</Typography.Text>
          {!site.enabled ? <Tag>{t('common:field.disabled')}</Tag> : null}
        </Flex>
      ),
      children: (site.accounts ?? []).map((account) => ({
        key: `account:${account.id}`,
        title: (
          <Flex align="center" gap="small" wrap>
            <Typography.Text>{account.name}</Typography.Text>
            {!account.enabled ? <Tag>{t('common:field.disabled')}</Tag> : null}
          </Flex>
        ),
        children: (account.tokens ?? []).map((token) => ({
          key: `token:${token.id}`,
          title: (
            <Flex align="center" gap="small" wrap>
              <Typography.Text>{token.name}</Typography.Text>
              {!token.enabled ? <Tag>{t('common:field.disabled')}</Tag> : null}
              {!token.hasKey ? <Tag color="error">{t('editor.source.missingKey')}</Tag> : null}
              <Typography.Text type="secondary">
                {t('editor.source.modelCount', { count: token.modelCount })}
              </Typography.Text>
              <Tooltip title={t('editor.source.rateHint')}>
                <Typography.Text type="secondary">
                  {t('editor.source.rate', {
                    rate: formatRate(token.windowRate, locale),
                    source: enumLabel('rateSource', token.windowRateSource),
                  })}
                </Typography.Text>
              </Tooltip>
            </Flex>
          ),
        })),
      })),
    }));
  }, [sources, t, locale, i18n.language]);

  const filteredCatalogModels = useMemo(() => {
    const models = catalog?.models ?? [];
    const keyword = catalogSearch.trim().toLowerCase();
    return keyword ? models.filter((model) => model.name.toLowerCase().includes(keyword)) : models;
  }, [catalog, catalogSearch]);

  const catalogTreeData = useMemo<TreeDataNode[]>(
    () =>
      filteredCatalogModels.map((model) => ({
        key: `model:${model.name}`,
        title: (
          <Flex align="center" gap="small" wrap>
            <Typography.Text>{model.name}</Typography.Text>
            {!model.enabled ? <Tag>{t('editor.scope.catalogRouteDisabled')}</Tag> : null}
            <Typography.Text type="secondary">
              {t('editor.scope.catalogSourceCount', { count: model.sources })}
            </Typography.Text>
          </Flex>
        ),
      })),
    [filteredCatalogModels, t, i18n.language],
  );

  const allowedModelKeys = useMemo(() => {
    const rules = new Set(scope.allow.map((rule) => rule.toLowerCase()));
    return (catalog?.models ?? [])
      .filter((model) => rules.has(model.name.toLowerCase()))
      .map((model) => `model:${model.name}`);
  }, [catalog, scope.allow]);

  const initialValues = useMemo<EditorFormValues>(
    () => ({
      name: initial?.name ?? '',
      enabled: initial?.enabled ?? true,
      expiresAt: initial?.expiresAt ? wallClockInZone(initial.expiresAt, timeZone) : '',
      strategy: initial?.strategy ?? '',
      minRate: initial?.minRate ?? null,
      maxRate: initial?.maxRate ?? null,
      maxRpm: initial?.maxRpm ?? 0,
      maxInflight: initial?.maxInflight ?? 0,
      budgetMicro: microInputValue(initial?.budgetMicro),
      maxRequestMicro: microInputValue(initial?.maxRequestMicro),
    }),
    [initial, timeZone],
  );

  const authorization = useMemo(() => ({
    siteIds: source.siteIds,
    accountIds: source.accountIds,
    tokenIds: source.tokenIds,
    sourceRules: normalizeSourceRules(source.sourceRules),
    scope: {
      mode: scope.mode,
      allow: scope.mode === 'all' ? [] : cleanRules(scope.allow),
      exclude: cleanRules(scope.exclude),
    },
  }), [scope, source]);

  // FR-DK-033: background preview sends only static authorization fields.
  const previewInput = JSON.stringify({ ...authorization, minRate: minRate ?? undefined, maxRate: maxRate ?? undefined });
  const previewKey = JSON.stringify([previewInput, catalog?.version]);
  useEffect(() => setSubmitPreview(null), [previewKey]);

  const focusPreview = () => {
    previewPanel.current?.focus({ preventScroll: true });
    previewPanel.current?.scrollIntoView({ block: 'start' });
  };

  const applySourceCheck = (keys: readonly (string | number | bigint)[]) => {
    const known = collapseSourceChecked(keys, sourceIndex);
    setSource((prev) => ({
      ...prev,
      // IDs missing from the current tree are kept so a failed tree load or a
      // deleted source does not quietly widen the policy.
      siteIds: mergeIds(prev.siteIds.filter((id) => !sourceIndex.siteById.has(id)), known.siteIds),
      accountIds: mergeIds(
        prev.accountIds.filter((id) => !sourceIndex.accountById.has(id)),
        known.accountIds,
      ),
      tokenIds: mergeIds(
        prev.tokenIds.filter((id) => !sourceIndex.tokenById.has(id)),
        known.tokenIds,
      ),
    }));
  };

  const removeSource = (kind: SourceKind, id: number) => {
    setSource((prev) => {
      if (kind === 'site') return { ...prev, siteIds: prev.siteIds.filter((value) => value !== id) };
      if (kind === 'account') {
        return { ...prev, accountIds: prev.accountIds.filter((value) => value !== id) };
      }
      return { ...prev, tokenIds: prev.tokenIds.filter((value) => value !== id) };
    });
  };

  const setRule = (layer: keyof SourceRules, values: string[]) => {
    setSource((prev) => ({
      ...prev,
      sourceRules: { ...prev.sourceRules, [layer]: values },
    }));
  };

  const buildDraft = (values: EditorFormValues): KeyPolicy | null => {
    const budget = parseMicroInput(values.budgetMicro);
    const requestBudget = parseMicroInput(values.maxRequestMicro);
    if (!budget.ok || !requestBudget.ok) return null;
    const expires = (values.expiresAt ?? '').trim();
    const draft: KeyPolicy = {
      name: values.name.trim(),
      enabled: values.enabled,
      maxRpm: values.maxRpm ?? 0,
      maxInflight: values.maxInflight ?? 0,
      budgetMicro: budget.value,
      maxRequestMicro: requestBudget.value,
      strategy: values.strategy ?? '',
      ...authorization,
    };
    if (expires) {
      // Keep the server's exact RFC3339 instant when the operator did not edit
      // the field; a wall-clock round trip can differ across DST or sub-second
      // precision (FR-DK-008).
      const originalExpiry = initial?.expiresAt;
      draft.expiresAt =
        originalExpiry && expires === wallClockInZone(originalExpiry, timeZone)
          ? originalExpiry
          : expires;
    }
    if (values.minRate !== null && values.minRate !== undefined) draft.minRate = values.minRate;
    if (values.maxRate !== null && values.maxRate !== undefined) draft.maxRate = values.maxRate;
    if (initial) {
      if (initial.version !== null && initial.version !== undefined) draft.version = initial.version;
      if (initial.revoked) draft.revoked = true;
    }
    return draft;
  };

  const handleSubmit = async (values: EditorFormValues) => {
    if (submitLock.current || saving || versionConflict) return;
    const draft = buildDraft(values);
    if (!draft) return;
    submitLock.current = true;
    onSubmittingChange(true);
    setSubmitting(true);
    setSubmitPreview(null);
    try {
      try {
        const result = await api.previewKey(draft);
        setSubmitPreview({ status: 'ready', result });
        if (result.visible.length === 0) message.warning(t('editor.preview.noneVisible'));
      } catch (error) {
        setSubmitPreview({ status: 'error', error });
        // FR-DK-033: a 4xx preview response is a refusal of the draft, so stop.
        if (isPreviewRejection(error)) {
          focusPreview();
          return;
        }
        message.warning(t('editor.preview.unavailableProceed'));
      }
      await onSave(draft);
    } finally {
      submitLock.current = false;
      onSubmittingChange(false);
      setSubmitting(false);
    }
  };

  const onModeChange = (mode: ScopeValue['mode']) => {
    setScope((prev) => (mode === 'all' ? { ...prev, mode: 'all', allow: [] } : { ...prev, mode: 'allow' }));
  };

  const onCatalogModelCheck = (modelName: string, checked: boolean) => {
    const lower = modelName.toLowerCase();
    setScope((prev) => {
      if (checked) {
        return prev.allow.some((rule) => rule.toLowerCase() === lower)
          ? prev
          : { ...prev, allow: [...prev.allow, modelName] };
      }
      return { ...prev, allow: prev.allow.filter((rule) => rule.toLowerCase() !== lower) };
    });
  };

  const sourceHasSelection =
    source.siteIds.length + source.accountIds.length + source.tokenIds.length > 0;

  const configuration = (
      <Flex vertical gap="small">
        {revoked ? <Alert type="warning" showIcon message={t('editor.revokedWarning')} /> : null}
        {versionConflict && saveError ? (
          <Alert
            type="error"
            showIcon
            message={t('editor.conflict.title')}
            description={<ErrorDetail error={saveError} />}
            action={
              <Button size="small" loading={reloading} onClick={onReload}>
                {t('editor.conflict.reload')}
              </Button>
            }
          />
        ) : null}
        {saveError && !versionConflict ? (
          <Alert type="error" showIcon message={t('common:state.errorTitle')} description={<ErrorDetail error={saveError} />} />
        ) : null}

        <Divider orientation="left">{t('editor.sections.basics')}</Divider>
        <Form.Item
          label={t('common:field.name')}
          name="name"
          rules={[
            { required: true, whitespace: true, message: t('common:validation.name') },
            { max: 200, message: t('editor.validation.nameMax') },
          ]}
        >
          <Input autoComplete="off" placeholder={t('editor.namePlaceholder')} />
        </Form.Item>
        <Row gutter={[16, 0]}>
          <Col xs={24} md={10}>
            <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
              <Switch
                checkedChildren={t('common:action.enable')}
                unCheckedChildren={t('common:action.disable')}
                disabled={revoked}
                aria-label={t('common:field.enabled')}
              />
            </Form.Item>
          </Col>
          <Col xs={24} md={14}>
            <Form.Item label={t('editor.strategy.label')} name="strategy">
              <Select
                options={[
                  { value: '', label: t('editor.strategy.follow') },
                  ...STRATEGIES.map((value) => ({ value, label: enumLabel('strategy', value) })),
                ]}
              />
            </Form.Item>
          </Col>
        </Row>
        <Form.Item
          label={t('editor.expiresAt.label')}
          name="expiresAt"
          rules={[
            {
              validator: async (_, value) => {
                if (typeof value !== 'string' || isValidOperatorTimeInput(value)) return;
                throw new Error(t('editor.validation.expiresAt'));
              },
            },
          ]}
          extra={
            <Flex vertical gap="small">
              <Typography.Text type="secondary">
                {t('editor.expiresAt.hint', { timeZone })}
              </Typography.Text>
              {initial?.expiresAt ? (
                <Typography.Text type="secondary">
                  {t('editor.expiresAt.current', {
                    value: formatDateTime(initial.expiresAt, locale, timeZone),
                  })}
                </Typography.Text>
              ) : null}
            </Flex>
          }
        >
          <Input autoComplete="off" placeholder={t('editor.expiresAt.placeholder')} />
        </Form.Item>

        <Divider orientation="left">{t('editor.sections.models')}</Divider>
        <Form.Item label={t('editor.scope.mode')}>
          <Select<ScopeValue['mode']>
            value={scope.mode}
            onChange={onModeChange}
            aria-label={t('editor.scope.mode')}
            options={[
              { value: 'all', label: t('editor.scope.modeAll') },
              { value: 'allow', label: t('editor.scope.modeAllow') },
            ]}
          />
        </Form.Item>
        <Form.Item
          label={t('editor.scope.allow')}
          extra={
            <Typography.Text type="secondary">
              {scope.mode === 'all' ? t('editor.scope.allModeHint') : t('editor.scope.allowHint')}
            </Typography.Text>
          }
        >
          <Select
            mode="tags"
            allowClear
            disabled={scope.mode === 'all'}
            aria-label={t('editor.scope.allow')}
            value={scope.allow}
            onChange={(values: string[]) => {
              setScope((prev) => ({ ...prev, allow: values }));
            }}
            tokenSeparators={TOKEN_SEPARATORS}
            placeholder={t('editor.rules.placeholder')}
          />
        </Form.Item>
        <Form.Item
          label={t('editor.scope.exclude')}
          extra={<Typography.Text type="secondary">{t('editor.scope.excludeHint')}</Typography.Text>}
        >
          <Select
            mode="tags"
            allowClear
            aria-label={t('editor.scope.exclude')}
            value={scope.exclude}
            onChange={(values: string[]) => {
              setScope((prev) => ({ ...prev, exclude: values }));
            }}
            tokenSeparators={TOKEN_SEPARATORS}
            placeholder={t('editor.rules.placeholder')}
          />
        </Form.Item>
        <Form.Item
          label={t('editor.scope.catalog')}
          extra={<Typography.Text type="secondary">{t('editor.scope.catalogHint')}</Typography.Text>}
        >
          <Flex vertical gap="small">
            {catalogLoading && !catalog ? <Skeleton active paragraph={{ rows: 3 }} /> : null}
            {catalogError && !catalog ? (
              <Alert
                type="error"
                showIcon
                message={t('common:state.errorTitle')}
                description={<ErrorDetail error={catalogError} />}
                action={
                  <Button size="small" onClick={onCatalogRetry}>
                    {t('common:action.retry')}
                  </Button>
                }
              />
            ) : null}
            {catalog ? (
              catalog.models.length === 0 ? (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={t('editor.scope.catalogEmpty')}
                />
              ) : (
                <>
                  <Input
                    allowClear
                    prefix={<SearchOutlined />}
                    value={catalogSearch}
                    onChange={(event) => setCatalogSearch(event.target.value)}
                    onPressEnter={(event) => event.preventDefault()}
                    placeholder={t('editor.scope.catalogSearch')}
                    aria-label={t('editor.scope.catalogSearch')}
                  />
                  {filteredCatalogModels.length === 0 ? (
                    <Empty
                      image={Empty.PRESENTED_IMAGE_SIMPLE}
                      description={t('common:state.noMatchTitle')}
                    />
                  ) : (
                    <Tree
                      checkable
                      selectable={false}
                      disabled={busy || scope.mode === 'all'}
                      height={200}
                      defaultExpandAll
                      checkedKeys={allowedModelKeys}
                      treeData={catalogTreeData}
                      onCheck={(_, info) => {
                        const key = String(info.node.key);
                        if (!key.startsWith('model:')) return;
                        onCatalogModelCheck(key.slice('model:'.length), info.checked);
                      }}
                    />
                  )}
                </>
              )
            ) : null}
          </Flex>
        </Form.Item>

        <Divider orientation="left">{t('editor.sections.sources')}</Divider>
        <Form.Item
          label={t('editor.source.tree')}
          extra={<Typography.Text type="secondary">{t('editor.source.hint')}</Typography.Text>}
        >
          <Flex vertical gap="small">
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
            {sources ? (
              sources.sites.length === 0 ? (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={t('editor.source.empty')}
                />
              ) : (
                <Tree
                  checkable
                  disabled={busy}
                  selectable={false}
                  height={240}
                  defaultExpandAll={sourceExpandAll}
                  checkedKeys={sourceCheckedKeys(source)}
                  treeData={sourceTreeData}
                  onCheck={(checked) => {
                    const keys = Array.isArray(checked) ? checked : checked.checked;
                    applySourceCheck(keys);
                  }}
                />
              )
            ) : null}
          </Flex>
        </Form.Item>
        <Flex vertical gap="small">
          <Typography.Text strong>{t('editor.source.selected')}</Typography.Text>
          {sourceHasSelection ? (
            <Flex wrap gap="small">
              {source.siteIds.map((id) => {
                const site = sourceIndex.siteById.get(id);
                return (
                  <Tag key={`site:${id}`} closable={!busy} onClose={() => removeSource('site', id)}>
                    {site ? site.name : t('editor.source.missingRef', { id })}
                  </Tag>
                );
              })}
              {source.accountIds.map((id) => {
                const found = sourceIndex.accountById.get(id);
                return (
                  <Tag key={`account:${id}`} closable={!busy} onClose={() => removeSource('account', id)}>
                    {found
                      ? t('editor.source.accountLabel', {
                          site: found.site.name,
                          account: found.account.name,
                        })
                      : t('editor.source.missingRef', { id })}
                  </Tag>
                );
              })}
              {source.tokenIds.map((id) => {
                const found = sourceIndex.tokenById.get(id);
                return (
                  <Tag key={`token:${id}`} closable={!busy} onClose={() => removeSource('token', id)}>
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
          ) : (
            <Typography.Text type="secondary">{t('editor.source.unrestricted')}</Typography.Text>
          )}
        </Flex>
        <Form.Item
          label={t('editor.source.rulesSite')}
          extra={<Typography.Text type="secondary">{t('editor.rules.hint')}</Typography.Text>}
        >
          <Select
            mode="tags"
            allowClear
            aria-label={t('editor.source.rulesSite')}
            value={source.sourceRules.site}
            onChange={(values: string[]) => setRule('site', values)}
            tokenSeparators={TOKEN_SEPARATORS}
            placeholder={t('editor.rules.placeholder')}
          />
        </Form.Item>
        <Form.Item label={t('editor.source.rulesAccount')}>
          <Select
            mode="tags"
            allowClear
            aria-label={t('editor.source.rulesAccount')}
            value={source.sourceRules.account}
            onChange={(values: string[]) => setRule('account', values)}
            tokenSeparators={TOKEN_SEPARATORS}
            placeholder={t('editor.rules.placeholder')}
          />
        </Form.Item>
        <Form.Item label={t('editor.source.rulesToken')}>
          <Select
            mode="tags"
            allowClear
            aria-label={t('editor.source.rulesToken')}
            value={source.sourceRules.token}
            onChange={(values: string[]) => setRule('token', values)}
            tokenSeparators={TOKEN_SEPARATORS}
            placeholder={t('editor.rules.placeholder')}
          />
        </Form.Item>
        <Divider orientation="left">{t('editor.sections.rates')}</Divider>
        <Row gutter={[16, 0]}>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.minRate')}
              name="minRate"
              extra={<Typography.Text type="secondary">{t('editor.limits.rateHint')}</Typography.Text>}
              rules={[
                {
                  validator: async (_, value) => {
                    if (value === null || value === undefined) return;
                    if (typeof value === 'number' && Number.isFinite(value) && value >= 0) return;
                    throw new Error(t('editor.validation.rate'));
                  },
                },
              ]}
            >
              <InputNumber min={0} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.maxRate')}
              name="maxRate"
              dependencies={['minRate']}
              rules={[
                {
                  validator: async (_, value) => {
                    if (value !== null && value !== undefined) {
                      if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) {
                        throw new Error(t('editor.validation.rate'));
                      }
                    }
                    const min = form.getFieldValue('minRate') as number | null | undefined;
                    if (value !== null && value !== undefined && min !== null && min !== undefined && min > value) {
                      throw new Error(t('editor.validation.rateWindow'));
                    }
                  },
                },
              ]}
            >
              <InputNumber min={0} />
            </Form.Item>
          </Col>
        </Row>
        <Divider orientation="left">{t('editor.sections.limits')}</Divider>
        <Row gutter={[16, 0]}>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.maxRpm')}
              name="maxRpm"
              extra={<Typography.Text type="secondary">{t('editor.limits.maxRpmHint')}</Typography.Text>}
              rules={[
                { required: true, message: t('common:validation.required') },
                { type: 'number', min: 0, max: 100000, message: t('editor.validation.rpm') },
              ]}
            >
              <InputNumber min={0} max={100000} precision={0} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.maxInflight')}
              name="maxInflight"
              extra={<Typography.Text type="secondary">{t('editor.limits.maxInflightHint')}</Typography.Text>}
              rules={[
                { required: true, message: t('common:validation.required') },
                { type: 'number', min: 0, max: 1000, message: t('editor.validation.inflight') },
              ]}
            >
              <InputNumber min={0} max={1000} precision={0} />
            </Form.Item>
          </Col>
        </Row>
        <Row gutter={[16, 0]}>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.budgetMicro')}
              name="budgetMicro"
              extra={<Typography.Text type="secondary">{t('editor.limits.budgetMicroHint')}</Typography.Text>}
              rules={[
                {
                  validator: async (_, value) => {
                    if (isValidMicroInput(value ?? '')) return;
                    throw new Error(t('editor.validation.micro'));
                  },
                },
              ]}
            >
              <Input
                inputMode="numeric"
                autoComplete="off"
                placeholder={t('editor.limits.microPlaceholder')}
              />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              label={t('editor.limits.maxRequestMicro')}
              name="maxRequestMicro"
              extra={
                <Typography.Text type="secondary">
                  {t('editor.limits.maxRequestMicroHint')}
                </Typography.Text>
              }
              rules={[
                {
                  validator: async (_, value) => {
                    if (isValidMicroInput(value ?? '')) return;
                    throw new Error(t('editor.validation.micro'));
                  },
                },
              ]}
            >
              <Input
                inputMode="numeric"
                autoComplete="off"
                placeholder={t('editor.limits.microPlaceholder')}
              />
            </Form.Item>
          </Col>
        </Row>

      </Flex>
  );

  return (
    <Form<EditorFormValues>
      form={form}
      layout="vertical"
      initialValues={initialValues}
      className="flex h-full min-h-0 flex-col"
      disabled={busy}
      onValuesChange={() => setSubmitPreview(null)}
      onFinish={(values) => {
        void handleSubmit(values);
      }}
      scrollToFirstError={{ focus: true }}
    >
      {/* FR-UI-014: left-side editing does not scroll the desktop preview out of view. */}
      <Row wrap={!wide} className={wide ? 'min-h-0 flex-1 overflow-hidden' : 'min-h-0 flex-1 overflow-y-auto'}>
        <Col xs={24} lg={14} className={wide ? 'min-h-0 overflow-y-auto overscroll-contain p-4' : 'p-4'}>
          {configuration}
        </Col>
        <Col xs={24} lg={10} className={wide ? 'min-h-0 overflow-y-auto overscroll-contain p-4' : 'p-4'}>
          <section ref={previewPanel} tabIndex={-1} aria-label={t('editor.preview.title')}>
            <KeyLivePreview
              input={previewInput}
              revision={previewKey}
              busy={busy}
              submitted={submitPreview}
              onRetry={() => setSubmitPreview(null)}
            />
          </section>
        </Col>
      </Row>
      <Divider className="my-0" />
      <Flex justify="end" gap="small" wrap className="shrink-0 p-4">
        {!wide ? <Button onClick={focusPreview}>{t('editor.preview.jump')}</Button> : null}
        <Button type="primary" htmlType="submit" loading={busy} disabled={versionConflict}>
          {editing ? t('editor.save.update') : t('editor.save.create')}
        </Button>
      </Flex>
    </Form>
  );
}
