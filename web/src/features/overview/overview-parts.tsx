// DEC-011 / FR-UI-011 / FR-UX-007: presentational parts for the runtime overview.
// The page composes these; every part only consumes semantic theme classes and
// the HeroUI kit registered for this route (web/src/app/ui-kit.ts).

import type { ReactNode } from 'react';
import { Button, Card, Chip, Skeleton, Tooltip } from '@heroui/react';
import { InfoCircleOutlined } from '@ant-design/icons';
import { businessLabel, enumLabel, type BusinessState } from '@/lib/status';

const BUSINESS_CHIP_COLOR: Record<BusinessState, 'success' | 'warning' | 'danger' | 'default'> = {
  available: 'success',
  pending: 'warning',
  blocked: 'danger',
  disabled: 'default',
};

export type StepState = 'done' | 'todo' | 'unknown';

export interface LaneChannel {
  id: number;
  state: string;
  routeName: string;
  upstreamModel: string;
  tokenName: string | null;
}

export interface LaneGroup {
  key: string;
  name: string;
  channels: LaneChannel[];
}

export function BusinessChip({ state }: { state: BusinessState }) {
  return (
    <Chip color={BUSINESS_CHIP_COLOR[state]} variant="soft" size="sm">
      <Chip.Label>{businessLabel(state)}</Chip.Label>
    </Chip>
  );
}

export function StepStateChip({
  state,
  labels,
}: {
  state: StepState;
  labels: Record<StepState, string>;
}) {
  const color: 'success' | 'warning' | 'default' =
    state === 'done' ? 'success' : state === 'unknown' ? 'warning' : 'default';
  return (
    <Chip color={color} variant="soft" size="sm">
      <Chip.Label>{labels[state]}</Chip.Label>
    </Chip>
  );
}

/** One "label / value / hint" line; the value is the visual anchor of the row. */
export function StatRow({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="flex flex-col gap-1">
      {/* FR-UX-019: one line per metric keeps the overview columns the same height. */}
      <div className="flex items-baseline justify-between gap-3">
        <dt className="text-sm text-muted">{label}</dt>
        <dd className="text-base font-semibold text-foreground tabular-nums">{value}</dd>
      </div>
      {hint ? <span className="text-xs text-muted">{hint}</span> : null}
    </div>
  );
}

export function StateRow({ label, state }: { label: string; state: BusinessState }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <dt className="text-sm text-muted">{label}</dt>
      <dd>
        <BusinessChip state={state} />
      </dd>
    </div>
  );
}

export function LoadingLines({ lines = 3 }: { lines?: number }) {
  return (
    <div className="flex flex-col gap-3" aria-busy="true">
      <Skeleton className="h-8 w-24 rounded-lg" />
      {Array.from({ length: lines }).map((_, index) => (
        <Skeleton key={index} className="h-3 w-full rounded" />
      ))}
    </div>
  );
}

export function InlineValue({ loading, value }: { loading: boolean; value: string }) {
  if (loading) return <Skeleton className="h-4 w-16 rounded" />;
  return <span className="text-sm font-medium text-foreground tabular-nums">{value}</span>;
}

/**
 * DEC-011: implementation notes stay reachable but stop competing with numbers.
 * The text lives in a tooltip behind an icon instead of a body paragraph.
 */
export function InfoHint({ label, description }: { label: string; description: string }) {
  return (
    <Tooltip>
      <Tooltip.Trigger>
        <span className="text-muted" aria-label={label} title={description}>
          <InfoCircleOutlined aria-hidden="true" />
        </span>
      </Tooltip.Trigger>
      <Tooltip.Content>{description}</Tooltip.Content>
    </Tooltip>
  );
}

/**
 * A section card: title + optional secondary description + one optional action.
 * The description is deliberately quieter than the content so numbers stay the
 * visual anchor (DEC-011).
 */
export function SectionCard({
  title,
  description,
  hintLabel,
  action,
  actionPlacement = 'footer',
  children,
  className,
}: {
  title: string;
  description?: string;
  hintLabel?: string;
  action?: ReactNode;
  actionPlacement?: 'header' | 'footer';
  children: ReactNode;
  className?: string;
}) {
  return (
    <Card className={`flex h-full flex-col${className ? ` ${className}` : ''}`}>
      <Card.Header>
        {/* Narrow detail cards keep the header to title + hint; the action moves to the
            footer so a long label can never collide with the title (DEC-011). */}
        <div
          className={`flex items-start gap-3 ${
            actionPlacement === 'header' ? 'flex-wrap justify-between' : 'justify-start'
          }`}
        >
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <div className="flex items-center gap-2">
              <Card.Title>{title}</Card.Title>
              {description ? (
                <InfoHint label={hintLabel ?? title} description={description} />
              ) : null}
            </div>
          </div>
          {action && actionPlacement === 'header' ? (
            <div className="shrink-0">{action}</div>
          ) : null}
        </div>
      </Card.Header>
      <Card.Content className="flex flex-1 flex-col gap-3">{children}</Card.Content>
      {action && actionPlacement === 'footer' ? (
        <Card.Footer>
          <div className="flex flex-wrap items-center gap-2">{action}</div>
        </Card.Footer>
      ) : null}
    </Card>
  );
}

/** A quiet link-style action used as the single action of a section. */
export function SectionAction({ label, onPress }: { label: string; onPress: () => void }) {
  return (
    <Button size="sm" variant="ghost" className="text-sm font-normal text-muted" onPress={onPress}>
      {label}
    </Button>
  );
}

export type MetricTone = 'default' | 'warning' | 'danger';

const METRIC_VALUE_TONE: Record<MetricTone, string> = {
  default: 'text-foreground',
  warning: 'text-warning',
  danger: 'text-danger',
};

/** A primary metric: the number is the largest element on the page. */
export function BigMetric({
  label,
  value,
  hint,
  tone = 'default',
  loading = false,
}: {
  label: string;
  value: string;
  hint?: string;
  tone?: MetricTone;
  loading?: boolean;
}) {
  return (
    <div className="flex flex-col gap-2 rounded-lg border border-border bg-surface p-4">
      <span className="text-xs text-muted">{label}</span>
      {loading ? (
        <Skeleton className="h-8 w-24 rounded-lg" />
      ) : (
        <span className={`text-3xl font-semibold tracking-tight tabular-nums ${METRIC_VALUE_TONE[tone]}`}>
          {value}
        </span>
      )}
      {hint ? <span className="text-xs text-muted">{hint}</span> : null}
    </div>
  );
}

export interface StripItem {
  key: string;
  label: string;
  value: string;
  tone?: MetricTone;
}

const STRIP_DOT_TONE: Record<MetricTone, string> = {
  default: 'bg-success',
  warning: 'bg-warning',
  danger: 'bg-danger',
};

/** FR-UX-001/007: the always-visible conclusion strip above the fold. */
export function StatusStrip({ items }: { items: StripItem[] }) {
  return (
    <div className="flex flex-wrap items-center gap-x-8 gap-y-2 rounded-lg border border-border bg-surface px-4 py-3">
      {items.map((item) => (
        <div key={item.key} className="flex items-center gap-2">
          <span
            className={`h-2 w-2 shrink-0 rounded-full ${STRIP_DOT_TONE[item.tone ?? 'default']}`}
            aria-hidden="true"
          />
          <span className="text-sm text-muted">{item.label}</span>
          <span className="text-sm font-semibold text-foreground tabular-nums">{item.value}</span>
        </div>
      ))}
    </div>
  );
}

const CHANNEL_BLOCK_TONE: Record<string, string> = {
  ready: 'bg-success',
  cooling: 'bg-warning',
  disabled: 'bg-default',
};

function channelBlockTone(state: string): string {
  return CHANNEL_BLOCK_TONE[state] ?? 'bg-default';
}

export const LANE_STATES = ['ready', 'cooling', 'disabled'] as const;

/**
 * FR-UI-011 / DEC-011: one row per upstream site, one block per channel.
 * Color is never the only carrier: the legend and the per-row counts repeat the
 * state in words (FR-PAL-012).
 */
export function ChannelLanes({
  groups,
  legendLabel,
  countLabel,
  emptyLabel,
  emptyAction,
}: {
  groups: LaneGroup[];
  legendLabel: string;
  countLabel: (counts: Record<string, number>) => string;
  emptyLabel: string;
  emptyAction: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-4">
        <span className="text-xs text-muted">{legendLabel}</span>
        {LANE_STATES.map((state) => (
          <span key={state} className="flex items-center gap-2">
            <span
              className={`h-2 w-2 shrink-0 rounded-sm ${channelBlockTone(state)}`}
              aria-hidden="true"
            />
            <span className="text-xs text-muted">{enumLabel('channel', state)}</span>
          </span>
        ))}
      </div>
      {groups.length === 0 ? (
        <div className="flex flex-col items-start gap-3 rounded-lg border border-separator bg-surface-secondary p-4">
          <p className="text-sm text-muted">{emptyLabel}</p>
          {emptyAction}
        </div>
      ) : (
        <ul className="flex flex-col gap-3">
          {groups.map((group) => {
            const counts: Record<string, number> = {};
            for (const channel of group.channels) {
              counts[channel.state] = (counts[channel.state] ?? 0) + 1;
            }
            return (
              <li key={group.key} className="flex flex-col gap-2">
                <div className="flex flex-wrap items-baseline gap-3">
                  <span className="text-sm font-medium text-foreground">{group.name}</span>
                  <span className="text-xs text-muted tabular-nums">{countLabel(counts)}</span>
                </div>
                <div className="flex flex-wrap gap-1">
                  {group.channels.map((channel) => (
                    <span
                      key={channel.id}
                      title={`${channel.routeName} · ${channel.upstreamModel}${
                        channel.tokenName ? ` · ${channel.tokenName}` : ''
                      }`}
                      className={`h-3.5 w-3.5 rounded-sm ${channelBlockTone(channel.state)}`}
                    />
                  ))}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
