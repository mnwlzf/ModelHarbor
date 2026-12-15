import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Card,
  Col,
  DatePicker,
  Flex,
  Form,
  Input,
  Row,
  Select,
  Typography,
} from 'antd';
import dayjs, { type Dayjs } from 'dayjs';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { formatNumber } from '@/lib/format';
import { REPORT_PRESETS, shiftDay, type RangeViolation, type ReportPreset } from './report-range';
import type { ReportFilterController } from './use-report-filters';

// Shared filter bar for /cost, /pricing and /cache (FR-UI-004, FR-UI-005, FR-BILL-034).
// Every control writes the page's URL prefix through the controller; nothing is local state
// except the in-progress model search draft.
// The date picker blocks out-of-window dates; a hand-edited URL still reaches the backend,
// which answers 400 invalid_range and the page localizes that error.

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

interface ReportFilterBarProps {
  controller: ReportFilterController;
  extraLabel?: string;
  extra?: ReactNode;
}

interface Option {
  value: number;
  label: string;
}

export default function ReportFilterBar({ controller, extraLabel, extra }: ReportFilterBarProps) {
  const { t, i18n } = useTranslation('common');
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const {
    includeKey,
    today,
    timeZone,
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
    clearFilters,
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
    [sources, t, i18n.resolvedLanguage],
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
  }, [allAccounts, filters.siteId, filters.accountId, t, i18n.resolvedLanguage]);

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
  }, [allTokens, filters.siteId, filters.accountId, filters.tokenId, t, i18n.resolvedLanguage]);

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
  }, [keysQuery.data, filters.keyId, t, i18n.resolvedLanguage]);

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

  return (
    <Card
      size="small"
      title={t('filter.title')}
      extra={
        <Button size="small" disabled={!hasFilters} onClick={clearFilters}>
          {t('action.clearFilters')}
        </Button>
      }
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">
          {t('filter.windowSummary', {
            start: range.start,
            end: range.end,
            days: formatNumber(range.days, locale),
            timeZone,
          })}
        </Typography.Text>
        {range.violations.length > 0 ? (
          <Alert
            type="warning"
            showIcon
            message={t('filter.rangeInvalid', { reasons: violationText })}
          />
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
        <Form layout="vertical">
          <Row gutter={[12, 0]}>
            <Col xs={24} sm={12} md={8} xl={4}>
              <Form.Item label={t('filter.preset')}>
                <Select<ReportPreset>
                  size="small"
                  value={range.preset}
                  aria-label={t('filter.preset')}
                  options={REPORT_PRESETS.map((preset) => ({
                    value: preset,
                    label: t(PRESET_KEYS[preset]),
                  }))}
                  onChange={setPreset}
                />
              </Form.Item>
            </Col>
            {range.preset === 'custom' ? (
              <Col xs={24} sm={12} md={8} xl={6}>
                <Form.Item label={t('filter.customRange')}>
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
                </Form.Item>
              </Col>
            ) : null}
            <Col xs={24} sm={12} md={8} xl={4}>
              <Form.Item label={t('filter.site')}>
                <Select<number>
                  size="small"
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  value={filters.siteId}
                  loading={sourcesQuery.isLoading}
                  placeholder={t('filter.allSites')}
                  aria-label={t('filter.site')}
                  options={siteOptions}
                  onChange={(value?: number) => selectSite(value)}
                />
              </Form.Item>
            </Col>
            <Col xs={24} sm={12} md={8} xl={4}>
              <Form.Item label={t('filter.account')}>
                <Select<number>
                  size="small"
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  value={filters.accountId}
                  loading={sourcesQuery.isLoading}
                  placeholder={t('filter.allAccounts')}
                  aria-label={t('filter.account')}
                  options={accountOptions}
                  onChange={(value?: number) => selectAccount(value)}
                />
              </Form.Item>
            </Col>
            <Col xs={24} sm={12} md={8} xl={4}>
              <Form.Item label={t('filter.token')}>
                <Select<number>
                  size="small"
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  value={filters.tokenId}
                  loading={sourcesQuery.isLoading}
                  placeholder={t('filter.allTokens')}
                  aria-label={t('filter.token')}
                  options={tokenOptions}
                  onChange={(value?: number) => selectToken(value)}
                />
              </Form.Item>
            </Col>
            {includeKey ? (
              <Col xs={24} sm={12} md={8} xl={4}>
                <Form.Item label={t('filter.key')}>
                  <Select<number>
                    size="small"
                    allowClear
                    showSearch
                    optionFilterProp="label"
                    value={filters.keyId}
                    loading={keysQuery.isLoading}
                    placeholder={t('filter.allKeys')}
                    aria-label={t('filter.key')}
                    options={keyOptions}
                    onChange={(value?: number) => selectKey(value)}
                  />
                </Form.Item>
              </Col>
            ) : null}
            <Col xs={24} sm={12} md={8} xl={4}>
              <Form.Item label={t('filter.model')}>
                <Input.Search
                  size="small"
                  allowClear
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
              </Form.Item>
            </Col>
            {extra ? (
              <Col xs={24} sm={12} md={8} xl={4}>
                <Form.Item label={extraLabel}>{extra}</Form.Item>
              </Col>
            ) : null}
          </Row>
        </Form>
      </Flex>
    </Card>
  );
}
