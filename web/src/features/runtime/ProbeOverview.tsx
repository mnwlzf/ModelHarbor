import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Col, Flex, Row, Typography } from 'antd';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { conversionCountCells } from './probe-display';
import { useFormatLocale } from './runtimeFormat';
import { ConclusionBand } from '../cost/report-parts';

// FR-UI-019: probe overview is a read-only view of local probe records (FR-POOL-035).
// FR-UX-019: the overview is a compact band of stat bars instead of a stack of cards, so the
// matrix/timeline panel below keeps the remaining height for its own scrolling table body.
const PROBE_STATUSES = ['passed', 'pending', 'failed', 'retry'] as const;

interface ProbeOverviewProps {
  onOpenConfig: () => void;
  onOpenMatrix: () => void;
  onOpenTimeline: () => void;
}

export function ProbeOverview({ onOpenConfig, onOpenMatrix, onOpenTimeline }: ProbeOverviewProps) {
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
      <Row gutter={[12, 12]}>
        <Col xs={24} md={12}><Card size="small" title={t('runtime:tab.matrix')} extra={<Button type="link" onClick={onOpenMatrix}>{t('runtime:workbench.inspectMatrix')}</Button>}><Typography.Text type="secondary">{t('runtime:workbench.matrixHint')}</Typography.Text></Card></Col>
        <Col xs={24} md={12}><Card size="small" title={t('runtime:tab.timeline')} extra={<Button type="link" onClick={onOpenTimeline}>{t('runtime:workbench.inspectTimeline')}</Button>}><Typography.Text type="secondary">{t('runtime:workbench.timelineHint')}</Typography.Text></Card></Col>
      </Row>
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
        <Flex vertical gap="small">
        {/* DEC-017: the three overview bands are the shared conclusion-card band. They carry
            up to seventeen metrics, so they use the dense grid — otherwise the matrix below
            is pushed out of the first screen. */}
        <ConclusionBand
          dense
          title={t('runtime:overview.title')}
          loading={query.isFetching}
          items={[
            { key: 'tokens', label: t('runtime:overview.tokens'), value: countText(data.tokens) },
            {
              key: 'probesTotal',
              label: t('runtime:overview.probesTotal'),
              value: countText(data.probes.total),
            },
            ...PROBE_STATUSES.map((status) => ({
              key: status,
              label: enumLabel('probe', status),
              value: countText(data.probes[status]),
            })),
          ]}
          meta={t('runtime:overview.generatedAt', {
            at: formatDateTime(data.generatedAt, locale, timeZone),
          })}
        />

        {conversionCells ? (
          <ConclusionBand
            dense
            title={t('runtime:overview.conversionTitle')}
            items={conversionCells.map((cell) => ({
              key: cell.field,
              label:
                cell.field === 'total'
                  ? t('runtime:overview.conversionTotal')
                  : enumLabel('probe', cell.field),
              value: countText(cell.count),
            }))}
          />
        ) : null}

        <ConclusionBand
          dense
          title={t('runtime:overview.evidenceTitle')}
          items={[
            {
              key: 'evidenceTotal',
              label: t('runtime:overview.evidenceTotal'),
              value: countText(data.evidence.total),
            },
            {
              key: 'supported',
              label: enumLabel('support', 'supported'),
              value: countText(data.evidence.supported),
            },
            {
              key: 'unsupported',
              label: enumLabel('support', 'unsupported'),
              value: countText(data.evidence.unsupported),
            },
            // FR-POOL-034: failure attribution stays in its three classes; unknown stays "—".
            ...(failureEntries.length > 0
              ? failureEntries.map(([failureClass, count]) => ({
                  key: `failure-${failureClass}`,
                  label: enumLabel('failureClass', failureClass),
                  value: countText(count),
                }))
              : [
                  {
                    key: 'failureClasses',
                    label: t('runtime:overview.failureClasses'),
                    value: DASH,
                  },
                ]),
            {
              key: 'lastEventAt',
              label: t('runtime:overview.lastEventAt'),
              value: formatDateTime(data.lastEventAt, locale, timeZone),
            },
            {
              key: 'decisionsAvailable',
              label: t('runtime:overview.decisionsAvailable'),
              value: data.decisionsAvailable
                ? t('runtime:overview.decisionsReadable')
                : t('runtime:overview.decisionsUnreadable'),
              hint: data.decisionsAvailable
                ? t('runtime:overview.decisionsReadable')
                : t('runtime:overview.decisionsUnreadable'),
            },
          ]}
        />
        </Flex>
      </section>
    </>
  );
}
