import type { ReactNode } from 'react';
import { Tooltip } from 'antd';
import { DASH, formatDate, formatDateTime, formatShortTime } from '@/lib/format';
import { businessLabel, type BusinessState } from '@/lib/status';

// FR-UX-019: settings is not a table page (it keeps the padded app-shell content area),
// but its containers, density and status vocabulary follow the /requests data-page
// language: .mh-dp-card (1px --mh-border + --mh-radius-lg + --mh-bg-container),
// 11-12px type, dots next to status words and ellipsis + tooltip for long text.

export type DotTone = 'success' | 'warning' | 'error' | 'default';

const BUSINESS_DOT_TONE: Record<BusinessState, DotTone> = {
  available: 'success',
  pending: 'warning',
  blocked: 'error',
  disabled: 'default',
};

export function SettingsCard({
  title,
  extra,
  description,
  children,
}: {
  title: string;
  extra?: ReactNode;
  description?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="mh-dp-card flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-xs font-semibold text-foreground">{title}</h2>
        {extra ? <div className="ml-auto flex flex-wrap items-center gap-2">{extra}</div> : null}
      </div>
      {description ? <p className="mh-dp-secondary">{description}</p> : null}
      {children}
    </section>
  );
}

/** FR-UX-019: one status word plus its dot; the word never depends on colour alone. */
export function SettingsStatus({ state }: { state: BusinessState }) {
  return (
    <span className="mh-dp-status">
      <span className={`mh-dp-dot is-${BUSINESS_DOT_TONE[state]}`} aria-hidden="true" />
      {businessLabel(state)}
    </span>
  );
}

/**
 * FR-UX-013/019: a timestamp always reads "YYYY/MM/DD HH:mm:ss" in the business time zone.
 * The clock is the primary line, the date the secondary one, the full value in a tooltip.
 */
export function SettingsTime({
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
    <Tooltip title={formatDateTime(value, 'zh-CN', timeZone)}>
      <time className="mh-dp-time" dateTime={value}>
        {clock}
        <span className="mh-dp-time-date">{day}</span>
      </time>
    </Tooltip>
  );
}

export interface SettingsStat {
  key: string;
  label: string;
  value: ReactNode;
  hint?: string;
  tone?: DotTone;
}

/** FR-UX-001/007/019: the conclusion bar above the fold; every 口径 stays in a tooltip. */
export function SettingsStatBar({
  items,
  meta,
}: {
  items: SettingsStat[];
  meta?: ReactNode;
}) {
  return (
    <div className="mh-dp-statbar">
      {items.map((item) => (
        <Tooltip key={item.key} title={item.hint}>
          <span className="mh-dp-stat">
            {item.tone ? (
              <span className={`mh-dp-dot is-${item.tone}`} aria-hidden="true" />
            ) : null}
            <span>{item.label}</span>
            <b className="mh-dp-stat-value">{item.value}</b>
          </span>
        </Tooltip>
      ))}
      {meta ? <span className="mh-dp-statbar-meta">{meta}</span> : null}
    </div>
  );
}

/** Long text is truncated to one line; the full value stays reachable on hover. */
export function SettingsEllipsis({ text }: { text: string }) {
  return (
    <Tooltip title={text}>
      <span className="mh-dp-wrap max-w-full truncate">{text}</span>
    </Tooltip>
  );
}
