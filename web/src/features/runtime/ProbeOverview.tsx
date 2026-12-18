import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Tooltip } from 'antd';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { conversionCountCells } from './probe-display';
import { useFormatLocale } from './runtimeFormat';

// FR-UI-019: probe overview is a read-only view of local probe records (FR-POOL-035).
// FR-UX-019: the overview is a compact band of stat bars instead of a stack of cards, so the
// matrix/timeline panel below keeps the remaining height for its own scrolling table body.
const PROBE_STATUSES = ['passed', 'pending', 'failed', 'retry'] as const;

interface ProbeOverviewProps {
  onOpenConfig: () => void;
}

export function ProbeOverview({ onOpenConfig }: ProbeOverviewProps) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const query = useQuery({
    queryKey: ['probe-flow', 'overview'],
    queryFn: api.probeFlowOverview,
  });

  if (query.isLoading) {
    return (
      <section className="mh-dp-card">
        <LoadingBlock rows={3} />
      </section>
    );
  }

  if (query.isError) {
    return (
      <section className="mh-dp-card">
        <ErrorNotice
          error={query.error}
          onRetry={() => {
            void query.refetch();
          }}
          retrying={query.isFetching}
        />
      </section>
    );
  }

  const data = query.data;
  if (!data) return null;

  const failureEntries = Object.entries(data.failureClasses);
  // FR-POOL-024: hide the conversion block when an older backend omits overview.conversion;
  // omitted individual counts render as "—" instead of a fabricated 0.
  const conversionCells = conversionCountCells(data.conversion);
  const countText = (value: number | null | undefined) =>
    value === null || value === undefined ? DASH : formatNumber(value, locale);

  return (
    <>
      {!data.decisionsAvailable ? (
        // GAP-M0-10: the M0 backend has no probe decision reader; never fabricate decision rows.
        <Alert
          type="warning"
          showIcon
          message={t('runtime:overview.decisionsUnavailableTitle')}
          description={t('runtime:overview.decisionsUnavailableDescription')}
        />
      ) : null}
      {data.probes.total === 0 ? (
        <Alert
          type="info"
          showIcon
          message={t('runtime:overview.emptyTitle')}
          description={t('runtime:overview.emptyDescription')}
          action={
            <Button size="small" onClick={onOpenConfig}>
              {t('runtime:overview.openConfig')}
            </Button>
          }
        />
      ) : null}

      <section className="mh-dp-card">
        <div className={`mh-dp-statbar${query.isFetching ? ' is-loading' : ''}`}>
          <span className="mh-dp-quicklabel">{t('runtime:overview.title')}</span>
          <span className="mh-dp-stat">
            <span>{t('runtime:overview.tokens')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">{countText(data.tokens)}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{t('runtime:overview.probesTotal')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">{countText(data.probes.total)}</b>
          </span>
          {PROBE_STATUSES.map((status) => (
            <span key={status} className="mh-dp-stat">
              <span>{enumLabel('probe', status)}</span>
              <b className="mh-dp-stat-value mh-dp-numeric">{countText(data.probes[status])}</b>
            </span>
          ))}
          <span className="mh-dp-statbar-meta">
            {t('runtime:overview.generatedAt', {
              at: formatDateTime(data.generatedAt, locale, timeZone),
            })}
          </span>
        </div>

        {conversionCells ? (
          <div className="mh-dp-statbar">
            <span className="mh-dp-quicklabel">{t('runtime:overview.conversionTitle')}</span>
            {conversionCells.map((cell) => (
              <span key={cell.field} className="mh-dp-stat">
                <span>
                  {cell.field === 'total'
                    ? t('runtime:overview.conversionTotal')
                    : enumLabel('probe', cell.field)}
                </span>
                <b className="mh-dp-stat-value mh-dp-numeric">{countText(cell.count)}</b>
              </span>
            ))}
          </div>
        ) : null}

        <div className="mh-dp-statbar">
          <span className="mh-dp-quicklabel">{t('runtime:overview.evidenceTitle')}</span>
          <span className="mh-dp-stat">
            <span>{t('runtime:overview.evidenceTotal')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">{countText(data.evidence.total)}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('support', 'supported')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">{countText(data.evidence.supported)}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('support', 'unsupported')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {countText(data.evidence.unsupported)}
            </b>
          </span>
          {/* FR-POOL-034: failure attribution stays in its three classes; unknown stays "—". */}
          {failureEntries.length > 0 ? (
            failureEntries.map(([failureClass, count]) => (
              <span key={failureClass} className="mh-dp-stat">
                <span>{enumLabel('failureClass', failureClass)}</span>
                <b className="mh-dp-stat-value mh-dp-numeric">{countText(count)}</b>
              </span>
            ))
          ) : (
            <span className="mh-dp-stat">
              <span>{t('runtime:overview.failureClasses')}</span>
              <b className="mh-dp-stat-value">{DASH}</b>
            </span>
          )}
          <span className="mh-dp-stat">
            <span>{t('runtime:overview.lastEventAt')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatDateTime(data.lastEventAt, locale, timeZone)}
            </b>
          </span>
          <Tooltip
            title={
              data.decisionsAvailable
                ? t('runtime:overview.decisionsReadable')
                : t('runtime:overview.decisionsUnreadable')
            }
          >
            <span className="mh-dp-stat">
              <span>{t('runtime:overview.decisionsAvailable')}</span>
              <span className="mh-dp-status">
                <i className={`mh-dp-dot is-${data.decisionsAvailable ? 'success' : 'warning'}`} />
                {data.decisionsAvailable
                  ? t('runtime:overview.decisionsReadable')
                  : t('runtime:overview.decisionsUnreadable')}
              </span>
            </span>
          </Tooltip>
        </div>
      </section>
    </>
  );
}
