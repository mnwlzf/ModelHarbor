import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Card,
  Col,
  Descriptions,
  Divider,
  Flex,
  Row,
  Space,
  Statistic,
  Tag,
  Typography,
} from 'antd';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { useFormatLocale } from './runtimeFormat';

// FR-UI-019: probe overview is a read-only view of local probe records (FR-POOL-035).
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
      <Card title={t('runtime:overview.title')}>
        <LoadingBlock rows={4} />
      </Card>
    );
  }

  if (query.isError) {
    return (
      <Card title={t('runtime:overview.title')}>
        <ErrorNotice
          error={query.error}
          onRetry={() => {
            void query.refetch();
          }}
          retrying={query.isFetching}
        />
      </Card>
    );
  }

  const data = query.data;
  if (!data) return null;

  const failureEntries = Object.entries(data.failureClasses);

  return (
    <Flex vertical gap="middle">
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
          action={<Button onClick={onOpenConfig}>{t('runtime:overview.openConfig')}</Button>}
        />
      ) : null}
      <Card
        title={t('runtime:overview.title')}
        extra={
          <Tag>
            {t('runtime:overview.generatedAt', {
              at: formatDateTime(data.generatedAt, locale, timeZone),
            })}
          </Tag>
        }
      >
        <Flex vertical gap="middle">
          <Row gutter={[16, 16]}>
            <Col xs={12} sm={8} md={4}>
              <Statistic title={t('runtime:overview.tokens')} value={data.tokens} />
            </Col>
            <Col xs={12} sm={8} md={4}>
              <Statistic title={t('runtime:overview.probesTotal')} value={data.probes.total} />
            </Col>
            {PROBE_STATUSES.map((status) => (
              <Col key={status} xs={12} sm={8} md={4}>
                <Statistic title={enumLabel('probe', status)} value={data.probes[status]} />
              </Col>
            ))}
          </Row>
          <Divider />
          <Row gutter={[16, 16]}>
            <Col xs={12} md={8}>
              <Statistic title={t('runtime:overview.evidenceTotal')} value={data.evidence.total} />
            </Col>
            <Col xs={12} md={8}>
              <Statistic
                title={enumLabel('support', 'supported')}
                value={data.evidence.supported}
              />
            </Col>
            <Col xs={12} md={8}>
              <Statistic
                title={enumLabel('support', 'unsupported')}
                value={data.evidence.unsupported}
              />
            </Col>
          </Row>
          <Descriptions
            bordered
            size="small"
            column={{ xs: 1, md: 2 }}
            items={[
              {
                key: 'failureClasses',
                label: t('runtime:overview.failureClasses'),
                children:
                  failureEntries.length > 0 ? (
                    <Space size={[4, 4]} wrap>
                      {failureEntries.map(([failureClass, count]) => (
                        <Tag key={failureClass}>
                          {t('runtime:overview.failureClassCount', {
                            label: enumLabel('failureClass', failureClass),
                            count: formatNumber(count, locale),
                          })}
                        </Tag>
                      ))}
                    </Space>
                  ) : (
                    <Typography.Text type="secondary">{DASH}</Typography.Text>
                  ),
              },
              {
                key: 'lastEventAt',
                label: t('runtime:overview.lastEventAt'),
                children: formatDateTime(data.lastEventAt, locale, timeZone),
              },
              {
                key: 'decisionsAvailable',
                label: t('runtime:overview.decisionsAvailable'),
                children: (
                  <Tag color={data.decisionsAvailable ? 'success' : 'warning'}>
                    {data.decisionsAvailable
                      ? t('runtime:overview.decisionsReadable')
                      : t('runtime:overview.decisionsUnreadable')}
                  </Tag>
                ),
              },
            ]}
          />
        </Flex>
      </Card>
    </Flex>
  );
}
