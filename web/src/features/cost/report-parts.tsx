import type { KeyboardEvent, ReactNode } from 'react';
import { Alert, Button, Card, Col, Flex, Row, Skeleton, Tooltip, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { errorText, requestIdOf } from '@/lib/errors';
import { DASH } from '@/lib/format';

// Shared presentation pieces for /cost, /pricing and /cache (antd only).

interface ReportErrorProps {
  title: string;
  error: unknown;
  onRetry: () => void;
  retrying?: boolean;
  /** FR-UX-008: next step for the operator (open the request log, check settings, ...). */
  triage?: ReactNode;
}

// FR-I18N-006: localize by stable code and keep the request ID for support.
// FR-UX-004: the error stays on one level (page banner): retry plus a triage entry point.
export function ReportError({ title, error, onRetry, retrying, triage }: ReportErrorProps) {
  const { t } = useTranslation('common');
  const requestId = requestIdOf(error);
  return (
    <Alert
      type="error"
      showIcon
      message={title}
      description={
        <Flex vertical gap={4}>
          <Typography.Text>{errorText(error)}</Typography.Text>
          {requestId ? (
            <Typography.Text type="secondary">
              {t('api.requestId')}: {requestId}
            </Typography.Text>
          ) : null}
        </Flex>
      }
      action={
        <Flex vertical gap={4} align="flex-end">
          <Button size="small" loading={retrying} onClick={onRetry}>
            {t('action.retry')}
          </Button>
          {triage}
        </Flex>
      }
    />
  );
}

export interface MetricCardProps {
  label: string;
  hint?: string;
  value: string;
  note?: string;
  extra?: ReactNode;
  loading?: boolean;
  active?: boolean;
  onClick?: () => void;
}

// DEC-013: one conclusion-card look for /cost, /pricing and /cache, aligned with the
// overview metrics. The value is the largest element; a real 0 or an unknown "—"
// stays a number (AGENTS 3.1) but uses the secondary ink so it stops competing
// with the values that need attention.
export function MetricCard({ label, hint, value, note, extra, loading, active, onClick }: MetricCardProps) {
  const clickable = Boolean(onClick);
  const quiet = value === '0' || value === DASH;
  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (!clickable) return;
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      onClick?.();
    }
  };
  return (
    // FR-UX-019: a row of conclusion cards must read as one band, so the card fills
    // the (stretched) column height instead of ending at its own content height.
    <Card
      size="small"
      className="h-full"
      hoverable={clickable}
      onClick={onClick}
      tabIndex={clickable ? 0 : undefined}
      role={clickable ? 'button' : undefined}
      aria-pressed={clickable ? Boolean(active) : undefined}
      onKeyDown={clickable ? handleKeyDown : undefined}
    >
      <Flex vertical gap={4}>
        {hint ? (
          <Tooltip title={hint}>
            <span className="text-xs text-muted">{label}</span>
          </Tooltip>
        ) : (
          <span className="text-xs text-muted">{label}</span>
        )}
        {loading ? (
          <Skeleton active paragraph={false} title={{ width: 96 }} />
        ) : (
          <span
            className={`text-3xl font-semibold tracking-tight tabular-nums ${
              quiet ? 'text-muted' : 'text-foreground'
            }`}
          >
            {value}
          </span>
        )}
        {note ? <span className="text-xs text-muted">{note}</span> : null}
        {extra}
      </Flex>
    </Card>
  );
}

export interface ConclusionItem {
  key: string;
  label: string;
  /** Already formatted; an unknown value must be DASH (AGENTS 3.1). */
  value: string;
  /** Basis of the number, one hover away. */
  hint?: string;
  /** In-place annotation under the value. */
  note?: string;
  active?: boolean;
  onClick?: () => void;
}

export interface ConclusionBandProps {
  items: ConclusionItem[];
  loading?: boolean;
  /** Optional small heading above the cards. */
  title?: string;
  /** Right side: updated-at, window summary, rule entry button, ... */
  meta?: ReactNode;
  /** Six cards per row instead of four, for bands that carry a dozen metrics. */
  dense?: boolean;
}

// DEC-017 / FR-UX-007 / FR-UX-019: one conclusion-card look for every antd data page.
// The band reuses MetricCard so the value stays the largest element and a real 0 or an
// unknown "—" keeps its number in the secondary ink. Pages keep the position of their own
// conclusion area; only the shape changes.
export function ConclusionBand({ items, loading, title, meta, dense }: ConclusionBandProps) {
  return (
    <Flex vertical gap={4}>
      {title || meta ? (
        <Flex justify="space-between" align="baseline" gap="small">
          <Typography.Text type="secondary">{title}</Typography.Text>
          {meta ? <Typography.Text type="secondary">{meta}</Typography.Text> : null}
        </Flex>
      ) : null}
      <Row gutter={[8, 8]}>
        {items.map((item) => (
          <Col key={item.key} xs={24} sm={12} md={dense ? 8 : 12} lg={dense ? 4 : 6}>
            <MetricCard
              label={item.label}
              hint={item.hint}
              value={item.value}
              note={item.note}
              active={item.active}
              onClick={item.onClick}
              loading={loading}
            />
          </Col>
        ))}
      </Row>
    </Flex>
  );
}
