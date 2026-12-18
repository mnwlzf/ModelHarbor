import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Button, DatePicker, Flex, Input, Select, Tag } from 'antd';
import dayjs, { type Dayjs } from 'dayjs';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { DASH } from '@/lib/format';
import {
  DEFAULT_REPORT_PRESET,
  REPORT_PRESETS,
  shiftDay,
  type RangeViolation,
  type ReportPreset,
} from '../cost/report-range';
import type { ReportFilterController } from '../cost/use-report-filters';

// FR-UX-019: the filter card of the full-screen data pages (/pricing, /cache). It keeps the
// URL contract of the shared report filter bar (FR-UI-004, FR-UI-005, FR-BILL-034) but
// renders the compact `.mh-dp-*` toolbar instead of a form card, so the table below owns
// the remaining height.
const PRESET_KEYS: Record<ReportPreset, string> = {
  today: 'filter.presetToday',
  yesterday: 'filter.presetYesterday',
  '7d': 'filter.preset7d',
  '30d': 'filter.preset30d',
  custom: 'filter.presetCustom',
};

const VIOLATION_KEYS: Record<RangeViolation, string> = {
  order: 'filter.violationOrder',
  future: 'filter.violationFuture',
  too_old: 'filter.violationTooOld',
  too_long: 'filter.violationTooLong',
};

interface Option {
  value: number;
  label: string;
}

export interface FilterTag {
  key: string;
  label: string;
  onClose?: () => void;
}

interface ReportFilterToolbarProps {
  controller: ReportFilterController;
  /** Page-specific control (for example the pricing "only show" select). */
  extra?: ReactNode;
  /** Page-specific active filter tags; they join the shared ones in the chips row. */
  extraTags?: FilterTag[];
  onClearAll: () => void;
  clearDisabled?: boolean;
  /** Right end of the toolbar: result count pill, column picker, refresh. */
  right?: ReactNode;
}

export default function ReportFilterToolbar({
  controller,
  extra,
  extraTags = [],
  onClearAll,
  clearDisabled,
  right,
}: ReportFilterToolbarProps) {
  const { t } = useTranslation('common');
  const {
    includeKey,
    today,
    range,
    filters,
    hasFilters,
    setPreset,
    setCustomRange,
    selectSite,
    selectAccount,
    selectToken,
    selectKey,
    setModel,
  } = controller;

  const sourcesQuery = useQuery({ queryKey: ['key-sources'], queryFn: api.keySources });
  const keysQuery = useQuery({
    queryKey: ['downstream-keys'],
    queryFn: api.listKeys,
    enabled: includeKey,
  });

  const [modelDraft, setModelDraft] = useState(filters.model ?? '');
  useEffect(() => {
    setModelDraft(filters.model ?? '');
  }, [filters.model]);

  const sources = useMemo(() => sourcesQuery.data?.sites ?? [], [sourcesQuery.data]);
  const allAccounts = useMemo(
    () => sources.flatMap((site) => site.accounts.map((account) => ({ site, account }))),
    [sources],
  );
  const allTokens = useMemo(
    () =>
      sources.flatMap((site) =>
        site.accounts.flatMap((account) => account.tokens.map((token) => ({ site, account, token }))),
      ),
    [sources],
  );

  const siteOptions = useMemo<Option[]>(
    () =>
      sources.map((site) => ({
        value: site.id,
        label: site.name || t('filter.siteFallback', { id: site.id }),
      })),
    [sources, t],
  );

  const accountOptions = useMemo<Option[]>(() => {
    const options: Option[] = allAccounts
      .filter(({ site }) => filters.siteId === undefined || site.id === filters.siteId)
      .map(({ site, account }) => ({
        value: account.id,
        label:
          [site.name, account.name].filter(Boolean).join(' / ') ||
          t('filter.accountFallback', { id: account.id }),
      }));
    if (filters.accountId !== undefined && !options.some((option) => option.value === filters.accountId)) {
      const found = allAccounts.find(({ account }) => account.id === filters.accountId);
      options.unshift({
        value: filters.accountId,
        label: found
          ? [found.site.name, found.account.name].filter(Boolean).join(' / ')
          : t('filter.accountFallback', { id: filters.accountId }),
      });
    }
    return options;
  }, [allAccounts, filters.siteId, filters.accountId, t]);

  const tokenOptions = useMemo<Option[]>(() => {
    const options: Option[] = allTokens
      .filter(
        ({ site, account }) =>
          (filters.siteId === undefined || site.id === filters.siteId) &&
          (filters.accountId === undefined || account.id === filters.accountId),
      )
      .map(({ site, account, token }) => ({
        value: token.id,
        label:
          [site.name, account.name, token.name].filter(Boolean).join(' / ') ||
          t('filter.tokenFallback', { id: token.id }),
      }));
    if (filters.tokenId !== undefined && !options.some((option) => option.value === filters.tokenId)) {
      const found = allTokens.find(({ token }) => token.id === filters.tokenId);
      options.unshift({
        value: filters.tokenId,
        label: found
          ? [found.site.name, found.account.name, found.token.name].filter(Boolean).join(' / ')
          : t('filter.tokenFallback', { id: filters.tokenId }),
      });
    }
    return options;
  }, [allTokens, filters.siteId, filters.accountId, filters.tokenId, t]);

  const keyOptions = useMemo<Option[]>(() => {
    const options: Option[] = (keysQuery.data ?? [])
      .filter((key): key is typeof key & { id: number } => key.id !== undefined)
      .map((key) => ({
        value: key.id,
        label: key.name || t('filter.keyFallback', { id: key.id }),
      }));
    if (filters.keyId !== undefined && !options.some((option) => option.value === filters.keyId)) {
      const found = (keysQuery.data ?? []).find((key) => key.id === filters.keyId);
      options.unshift({
        value: filters.keyId,
        label: found?.name || t('filter.keyFallback', { id: filters.keyId }),
      });
    }
    return options;
  }, [keysQuery.data, filters.keyId, t]);

  const optionsError = sourcesQuery.error ?? (includeKey ? keysQuery.error : null);

  const rangeValue: [Dayjs, Dayjs] = [dayjs(range.start), dayjs(range.end)];
  const disabledDate = (current: Dayjs | null): boolean => {
    if (!current) return false;
    const day = current.format('YYYY-MM-DD');
    return day > today || day < shiftDay(today, -30);
  };

  const applyModelDraft = () => {
    const next = modelDraft.trim();
    if (next !== (filters.model ?? '')) setModel(next || undefined);
  };

  const violationText = range.violations.map((violation) => t(VIOLATION_KEYS[violation])).join(', ');

  const labelOf = (options: Option[], value: number | undefined): string =>
    options.find((option) => option.value === value)?.label ?? String(value ?? DASH);

  const tags: FilterTag[] = [];
  tags.push({
    key: 'window',
    label: `${t('filter.preset')}: ${t(PRESET_KEYS[range.preset])} (${range.start} ~ ${range.end})`,
    onClose: range.preset === DEFAULT_REPORT_PRESET ? undefined : () => setPreset(DEFAULT_REPORT_PRESET),
  });
  if (filters.siteId !== undefined) {
    tags.push({
      key: 'site',
      label: `${t('filter.site')}: ${labelOf(siteOptions, filters.siteId)}`,
      onClose: () => selectSite(undefined),
    });
  }
  if (filters.accountId !== undefined) {
    tags.push({
      key: 'account',
      label: `${t('filter.account')}: ${labelOf(accountOptions, filters.accountId)}`,
      onClose: () => selectAccount(undefined),
    });
  }
  if (filters.tokenId !== undefined) {
    tags.push({
      key: 'token',
      label: `${t('filter.token')}: ${labelOf(tokenOptions, filters.tokenId)}`,
      onClose: () => selectToken(undefined),
    });
  }
  if (includeKey && filters.keyId !== undefined) {
    tags.push({
      key: 'key',
      label: `${t('filter.key')}: ${labelOf(keyOptions, filters.keyId)}`,
      onClose: () => selectKey(undefined),
    });
  }
  if (filters.model) {
    tags.push({
      key: 'model',
      label: `${t('filter.model')}: ${filters.model}`,
      onClose: () => setModel(undefined),
    });
  }
  const allTags = [...tags, ...extraTags];

  return (
    <section className="mh-dp-filters">
      <div className="mh-dp-toolbar">
        <Select<ReportPreset>
          size="small"
          className="w-28"
          value={range.preset}
          aria-label={t('filter.preset')}
          options={REPORT_PRESETS.map((preset) => ({ value: preset, label: t(PRESET_KEYS[preset]) }))}
          onChange={setPreset}
        />
        {range.preset === 'custom' ? (
          <DatePicker.RangePicker
            size="small"
            allowClear={false}
            value={rangeValue}
            format="YYYY-MM-DD"
            disabledDate={disabledDate}
            placeholder={[t('filter.fromDate'), t('filter.toDate')]}
            onChange={(values) => {
              if (values && values[0] && values[1]) {
                setCustomRange(values[0].format('YYYY-MM-DD'), values[1].format('YYYY-MM-DD'));
              }
            }}
          />
        ) : null}
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          className="w-36"
          value={filters.siteId}
          loading={sourcesQuery.isLoading}
          placeholder={t('filter.allSites')}
          aria-label={t('filter.site')}
          options={siteOptions}
          onChange={(value?: number) => selectSite(value)}
        />
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          className="w-36"
          value={filters.accountId}
          loading={sourcesQuery.isLoading}
          placeholder={t('filter.allAccounts')}
          aria-label={t('filter.account')}
          options={accountOptions}
          onChange={(value?: number) => selectAccount(value)}
        />
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          className="w-36"
          value={filters.tokenId}
          loading={sourcesQuery.isLoading}
          placeholder={t('filter.allTokens')}
          aria-label={t('filter.token')}
          options={tokenOptions}
          onChange={(value?: number) => selectToken(value)}
        />
        {includeKey ? (
          <Select<number>
            size="small"
            allowClear
            showSearch
            optionFilterProp="label"
            className="w-36"
            value={filters.keyId}
            loading={keysQuery.isLoading}
            placeholder={t('filter.allKeys')}
            aria-label={t('filter.key')}
            options={keyOptions}
            onChange={(value?: number) => selectKey(value)}
          />
        ) : null}
        <Input.Search
          size="small"
          allowClear
          className="w-40"
          value={modelDraft}
          placeholder={t('filter.modelPlaceholder')}
          aria-label={t('filter.model')}
          enterButton={t('action.search')}
          onChange={(event) => {
            setModelDraft(event.target.value);
            if (event.target.value === '') setModel(undefined);
          }}
          onSearch={(value) => {
            const next = value.trim();
            if (next !== (filters.model ?? '')) setModel(next || undefined);
          }}
          onBlur={applyModelDraft}
        />
        {extra}
        <div className="mh-dp-toolbar-right">{right}</div>
      </div>

      {allTags.length > 0 ? (
        <div className="mh-dp-chips">
          <div className="mh-dp-filter-tags">
            {allTags.map((tag) => (
              <Tag
                key={tag.key}
                className="mh-dp-filter-tag"
                closable={Boolean(tag.onClose)}
                onClose={tag.onClose}
              >
                {tag.label}
              </Tag>
            ))}
          </div>
          <Button type="link" size="small" disabled={clearDisabled ?? !hasFilters} onClick={onClearAll}>
            {t('action.clearFilters')}
          </Button>
        </div>
      ) : null}

      {range.violations.length > 0 || optionsError ? (
        <Flex vertical gap="small" className="mh-dp-toolbar-errors">
          {range.violations.length > 0 ? (
            <Alert type="warning" showIcon message={t('filter.rangeInvalid', { reasons: violationText })} />
          ) : null}
          {optionsError ? (
            <Alert
              type="warning"
              showIcon
              message={t('filter.optionsError')}
              description={errorText(optionsError)}
              action={
                <Button
                  size="small"
                  onClick={() => {
                    void sourcesQuery.refetch();
                    if (includeKey) void keysQuery.refetch();
                  }}
                >
                  {t('action.retry')}
                </Button>
              }
            />
          ) : null}
        </Flex>
      ) : null}
    </section>
  );
}
