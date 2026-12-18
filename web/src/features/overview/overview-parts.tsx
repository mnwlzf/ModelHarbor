// DEC-011 / FR-UI-011 / FR-UX-007 / FR-UX-019: presentational parts for the runtime overview.
// The page composes these; every part only consumes semantic theme classes, the shared
// .mh-dp-* data-page classes (same visual language as /requests) and the HeroUI kit
// registered for this route (web/src/app/ui-kit.ts).

import type { ReactNode } from 'react';
import { Button, Skeleton, Tooltip } from '@heroui/react';
import { InfoCircleOutlined } from '@ant-design/icons';
import { businessLabel, enumLabel, type BusinessState } from '@/lib/status';
import { DASH, formatDate, formatDateTime, formatShortTime } from '@/lib/format';

export type DotTone = 'success' | 'warning' | 'error' | 'default';

const BUSINESS_DOT_TONE: Record<BusinessState, DotTone> = {
  available: 'success',
  pending: 'warning',
  blocked: 'error',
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

/** FR-UX-019: one status word plus its dot; the word never depends on colour alone. */
export function StatusWord({ state }: { state: BusinessState }) {
  return (
    <span className="mh-dp-status">
      <span className={`mh-dp-dot is-${BUSINESS_DOT_TONE[state]}`} aria-hidden="true" />
      {businessLabel(state)}
    </span>
  );
}

export function StepStateChip({
  state,
  labels,
}: {
  state: StepState;
  labels: Record<StepState, string>;
}) {
  const tone: DotTone = state === 'done' ? 'success' : state === 'unknown' ? 'warning' : 'default';
  return (
    <span className="mh-dp-status">
      <span className={`mh-dp-dot is-${tone}`} aria-hidden="true" />
      {labels[state]}
    </span>
  );
}

/** One "label / value / hint" line; the value is the visual anchor of the row. */
export function StatRow({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="flex flex-col">
      {/* FR-UX-019: one line per metric keeps the overview columns the same height. */}
      <div className="flex items-baseline justify-between gap-2">
        <dt className="mh-dp-stat">{label}</dt>
        <dd className="mh-dp-stat-value">{value}</dd>
      </div>
      {hint ? <span className="mh-dp-secondary">{hint}</span> : null}
    </div>
  );
}

export function StateRow({ label, state }: { label: string; state: BusinessState }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <dt className="mh-dp-stat">{label}</dt>
      <dd>
        <StatusWord state={state} />
      </dd>
    </div>
  );
}

export function LoadingLines({ lines = 3 }: { lines?: number }) {
  return (
    <div className="flex flex-col gap-2" aria-busy="true">
      {Array.from({ length: lines }).map((_, index) => (
        <Skeleton key={index} className="h-3 w-full rounded" />
      ))}
    </div>
  );
}

export function InlineValue({ loading, value }: { loading: boolean; value: string }) {
  if (loading) return <Skeleton className="h-3 w-16 rounded" />;
  return <span className="mh-dp-stat-value">{value}</span>;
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
 * A section container: title + optional secondary description + one optional action.
 * FR-UX-019: the container is the shared .mh-dp-card (1px border, --mh-radius-lg,
 * --mh-bg-container) so the overview reads like the /requests data pages.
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
    <section className={`mh-dp-card flex h-full flex-col gap-2${className ? ` ${className}` : ''}`}>
      {/* Narrow detail cards keep the header to title + hint; the action moves to the
          footer so a long label can never collide with the title (DEC-011). */}
      <div
        className={`flex items-start gap-2 ${
          actionPlacement === 'header' ? 'flex-wrap justify-between' : 'justify-start'
        }`}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <h2 className="text-xs font-semibold text-foreground">{title}</h2>
          {description ? <InfoHint label={hintLabel ?? title} description={description} /> : null}
        </div>
        {action && actionPlacement === 'header' ? (
          <div className="shrink-0">{action}</div>
        ) : null}
      </div>
      <div className="flex flex-1 flex-col gap-2">{children}</div>
      {action && actionPlacement === 'footer' ? (
        <div className="flex flex-wrap items-center gap-2">{action}</div>
      ) : null}
    </section>
  );
}

/** A quiet link-style action used as the single action of a section. */
export function SectionAction({ label, onPress }: { label: string; onPress: () => void }) {
  return (
    <Button size="sm" variant="ghost" className="text-xs font-normal text-muted" onPress={onPress}>
      {label}
    </Button>
  );
}

export interface StatBarItem {
  key: string;
  label: string;
  value: string;
  /** The 口径 of the number; hovering the stat shows it, the bar itself stays compact. */
  hint?: string;
  tone?: DotTone;
}

/** FR-UX-001/007/019: the always-visible conclusion strip above the fold. */
export function StatBar({
  items,
  meta,
  loading = false,
}: {
  items: StatBarItem[];
  meta?: string | null;
  loading?: boolean;
}) {
  return (
    <div className={`mh-dp-statbar${loading ? ' is-loading' : ''}`}>
      {items.map((item) => {
        const body = (
          <span className="mh-dp-stat">
            {item.tone ? (
              <span className={`mh-dp-dot is-${item.tone}`} aria-hidden="true" />
            ) : null}
            <span>{item.label}</span>
            <b className="mh-dp-stat-value">{item.value}</b>
          </span>
        );
        if (!item.hint) return <span key={item.key}>{body}</span>;
        return (
          <Tooltip key={item.key}>
            <Tooltip.Trigger>
              <span>{body}</span>
            </Tooltip.Trigger>
            <Tooltip.Content>{item.hint}</Tooltip.Content>
          </Tooltip>
        );
      })}
      {meta ? <span className="mh-dp-statbar-meta">{meta}</span> : null}
    </div>
  );
}

/**
 * FR-UX-013/019: a timestamp always reads "YYYY/MM/DD HH:mm:ss" in the business time zone.
 * The clock is the primary line, the date the secondary one, the full value in a tooltip.
 */
export function TimeCell({
  value,
  timeZone,
}: {
  value: string | null | undefined;
  timeZone: string;
}) {
  if (!value) return <span className="mh-dp-time">{DASH}</span>;
  const clock = formatShortTime(value, 'zh-CN', timeZone);
  const day = formatDate(value, 'zh-CN', timeZone);
  if (clock === DASH) return <span className="mh-dp-time">{DASH}</span>;
  return (
    <Tooltip>
      <Tooltip.Trigger>
        <time className="mh-dp-time" dateTime={value}>
          {clock}
          <span className="mh-dp-time-date">{day}</span>
        </time>
      </Tooltip.Trigger>
      <Tooltip.Content>{formatDateTime(value, 'zh-CN', timeZone)}</Tooltip.Content>
    </Tooltip>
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
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-3">
        <span className="mh-dp-quicklabel">{legendLabel}</span>
        {LANE_STATES.map((state) => (
          <span key={state} className="mh-dp-status">
            <span
              className={`h-2 w-2 shrink-0 rounded-sm ${channelBlockTone(state)}`}
              aria-hidden="true"
            />
            {enumLabel('channel', state)}
          </span>
        ))}
      </div>
      {groups.length === 0 ? (
        <div className="flex flex-col items-start gap-2 rounded-lg border border-separator bg-surface-secondary p-3">
          <p className="mh-dp-secondary">{emptyLabel}</p>
          {emptyAction}
        </div>
      ) : (
        <ul className="flex flex-col gap-2">
          {groups.map((group) => {
            const counts: Record<string, number> = {};
            for (const channel of group.channels) {
              counts[channel.state] = (counts[channel.state] ?? 0) + 1;
            }
            return (
              <li key={group.key} className="flex min-w-0 flex-col gap-1">
                <div className="flex min-w-0 flex-wrap items-baseline gap-2">
                  <Tooltip>
                    <Tooltip.Trigger>
                      <span className="max-w-full truncate text-xs font-medium text-foreground">
                        {group.name}
                      </span>
                    </Tooltip.Trigger>
                    <Tooltip.Content>{group.name}</Tooltip.Content>
                  </Tooltip>
                  <span className="mh-dp-quicklabel mh-dp-numeric">{countLabel(counts)}</span>
                </div>
                <div className="flex flex-wrap gap-1">
                  {group.channels.map((channel) => (
                    <span
                      key={channel.id}
                      title={`${channel.routeName} · ${channel.upstreamModel}${
                        channel.tokenName ? ` · ${channel.tokenName}` : ''
                      }`}
                      className={`h-2.5 w-2.5 rounded-sm ${channelBlockTone(channel.state)}`}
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
