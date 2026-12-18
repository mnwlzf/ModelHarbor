import { Alert, App, Button, Flex, Form, InputNumber, Modal, Skeleton } from 'antd';
import { useMutation, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { get, put } from '@/api/client';
import { errorText } from '@/lib/errors';
import {
  BILLING_SCHEDULE_FIELDS,
  BILLING_SCHEDULE_PATH,
  parseBillingSchedule,
  type BillingSchedule,
} from './billing-schedule';
import { ReportError } from './report-parts';

const FORM_ID = 'billing-schedule';
const FIELD_LABELS: Record<keyof BillingSchedule, string> = {
  firstReadDelaySeconds: 'schedule.firstRead',
  pageIntervalSeconds: 'schedule.pageInterval',
  jitterSeconds: 'schedule.jitter',
  roundIntervalSeconds: 'schedule.roundInterval',
  accountBudgetPerHour: 'schedule.accountBudget',
  originBudgetPerHour: 'schedule.originBudget',
};

// FR-BILL-003: global collection pacing and read budgets.
export default function BillingScheduleModal({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation(['cost', 'common']);
  const { message } = App.useApp();
  const schedule = useQuery({
    queryKey: ['billing-schedule'],
    queryFn: async () => parseBillingSchedule(await get<unknown>(BILLING_SCHEDULE_PATH)),
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const save = useMutation({
    mutationFn: async (values: BillingSchedule) =>
      parseBillingSchedule(await put<unknown>(BILLING_SCHEDULE_PATH, parseBillingSchedule(values))),
    onSuccess: () => {
      void message.success(t('schedule.saved'));
      onClose();
    },
  });
  const pending = save.isPending;

  return (
    <Modal
      open
      title={t('schedule.title')}
      closable={!pending}
      keyboard={!pending}
      maskClosable={false}
      onCancel={onClose}
      footer={[
        <Button key="cancel" disabled={pending} onClick={onClose}>{t('common:action.cancel')}</Button>,
        <Button
          key="save"
          type="primary"
          htmlType="submit"
          form={FORM_ID}
          loading={pending}
          disabled={pending || schedule.isFetching || !schedule.isSuccess}
        >
          {t('common:action.save')}
        </Button>,
      ]}
    >
      <Flex vertical gap="middle">
        <Alert type="info" showIcon message={t('schedule.scope')} description={t('schedule.timing')} />
        {schedule.isPending ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : schedule.isError ? (
          <ReportError
            title={t('schedule.loadFailed')}
            error={schedule.error}
            onRetry={() => void schedule.refetch()}
            retrying={schedule.isFetching}
          />
        ) : (
          <Form<BillingSchedule>
            id={FORM_ID}
            layout="vertical"
            initialValues={schedule.data}
            disabled={pending}
            onFinish={(values) => save.mutate(values)}
          >
            {BILLING_SCHEDULE_FIELDS.map(({ name, min, max }) => (
              <Form.Item
                key={name}
                name={name}
                label={t(FIELD_LABELS[name])}
                rules={[
                  { required: true, message: t('common:validation.required') },
                  { type: 'integer', min, max, message: t('schedule.integerRange', { min, max }) },
                ]}
              >
                <InputNumber
                  controls={false}
                  changeOnBlur={false}
                  addonAfter={name.endsWith('Seconds') ? t('common:unit.seconds') : t('schedule.readsPerHour')}
                />
              </Form.Item>
            ))}
            {save.isError ? (
              <Alert type="error" showIcon message={t('schedule.saveFailed')} description={errorText(save.error)} />
            ) : null}
          </Form>
        )}
      </Flex>
    </Modal>
  );
}
