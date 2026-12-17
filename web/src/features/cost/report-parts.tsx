import type { KeyboardEvent, ReactNode } from 'react';
import { Alert, Button, Card, Flex, Skeleton, Tooltip, Typography } from 'antd';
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
