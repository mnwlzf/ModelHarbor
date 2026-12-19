import { Alert, App, Button, Checkbox, Flex, Form, Input, Skeleton, Tag } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ProfitSettings, ProfitSettingsInput } from '@/api/types';
import { ReportError } from '@/features/cost/report-parts';
import {
  parseProfitIds, parseProfitUserExclusions, PROFIT_REPORT_QUERY_KEY, PROFIT_SETTINGS_QUERY_KEY,
} from '@/features/profit/profit-utils';
import { SettingsCard } from './SettingsCard';

interface Fields {
  dsn?: string;
  clearDsn: boolean;
  groups: string;
  excludedGroups: string;
  excludedUsers: string;
}

function settingsFields(settings: ProfitSettings): Fields {
  return {
    dsn: '',
    clearDsn: false,
    groups: settings.groupIds.join('\n'),
    excludedGroups: settings.excludedGroupIds.join('\n'),
    excludedUsers: settings.excludedUsers.map(({ groupId, userId }) => `${groupId}:${userId}`).join('\n'),
  };
}

export function ProfitSettingsCard() {
  const { t } = useTranslation(['profit', 'common']);
  const query = useQuery({ queryKey: PROFIT_SETTINGS_QUERY_KEY, queryFn: api.profitSettings });
  return (
    <SettingsCard title={t('settings.title')} description={t('settings.description')}>
      {query.isPending ? <Skeleton active paragraph={{ rows: 6 }} /> : null}
      {query.isError ? (
        <ReportError title={t('settings.loadError')} error={query.error} retrying={query.isFetching} onRetry={() => void query.refetch()} />
      ) : null}
      {query.data ? <ProfitSettingsForm settings={query.data} /> : null}
    </SettingsCard>
  );
}

function ProfitSettingsForm({ settings }: { settings: ProfitSettings }) {
  const { t } = useTranslation(['profit', 'common']);
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<Fields>();
  const clearDsn = Form.useWatch('clearDsn', form);
  const save = useMutation({
    mutationFn: api.updateProfitSettings,
    // Do not retain a submitted DSN in the mutation cache after the form is gone.
    gcTime: 0,
    onSuccess: (saved) => {
      queryClient.setQueryData(PROFIT_SETTINGS_QUERY_KEY, saved);
      void queryClient.invalidateQueries({ queryKey: PROFIT_REPORT_QUERY_KEY });
      form.setFieldsValue(settingsFields(saved));
      save.reset();
      void message.success(t('settings.saved'));
    },
    onError: () => {
      form.setFieldValue('dsn', '');
    },
  });

  const submit = (values: Fields) => {
    const input: ProfitSettingsInput = {
      groupIds: parseProfitIds(values.groups ?? ''),
      excludedGroupIds: parseProfitIds(values.excludedGroups ?? ''),
      excludedUsers: parseProfitUserExclusions(values.excludedUsers ?? ''),
    };
    if (values.clearDsn) {
      modal.confirm({
        title: t('settings.clearConfirmTitle'),
        content: t('settings.clearConfirmText'),
        okText: t('settings.clearDsn'),
        okButtonProps: { danger: true },
        cancelText: t('common:action.cancel'),
        onOk: () => save.mutate({ ...input, dsn: '' }),
      });
    } else {
      const dsn = values.dsn?.trim();
      save.mutate(dsn ? { ...input, dsn } : input);
    }
  };

  const idRule = (parse: (value: string) => unknown, error: string) => ({
    validator: async (_: unknown, value?: string) => {
      try {
        parse(value ?? '');
      } catch {
        throw new Error(error);
      }
    },
  });

  return (
    <Flex vertical gap="small">
      <Flex><Tag>{settings.configured ? t('settings.configured') : t('settings.unconfigured')}</Tag></Flex>
      {save.isError ? <Alert type="error" showIcon message={t('settings.saveError')} description={t('settings.saveHelp')} /> : null}
      <Form form={form} layout="vertical" size="small" autoComplete="off" initialValues={settingsFields(settings)}
        disabled={save.isPending} scrollToFirstError validateTrigger="onBlur" onFinish={submit}>
        <Form.Item name="dsn" label={t('settings.dsn')} extra={t('settings.dsnHelp')}>
          <Input.Password disabled={clearDsn || save.isPending} autoComplete="new-password" spellCheck={false} />
        </Form.Item>
        {settings.configured ? (
          <Form.Item name="clearDsn" valuePropName="checked">
            <Checkbox>{t('settings.clearDsn')}</Checkbox>
          </Form.Item>
        ) : null}
        <Form.Item name="groups" label={t('settings.groups')} extra={t('settings.groupsHelp')}
          rules={[idRule(parseProfitIds, t('settings.invalidIds'))]}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} spellCheck={false} />
        </Form.Item>
        <Form.Item name="excludedGroups" label={t('settings.excludedGroups')} extra={t('settings.excludedGroupsHelp')}
          rules={[idRule(parseProfitIds, t('settings.invalidIds'))]}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} spellCheck={false} />
        </Form.Item>
        <Form.Item name="excludedUsers" label={t('settings.excludedUsers')} extra={t('settings.excludedUsersHelp')}
          rules={[idRule(parseProfitUserExclusions, t('settings.invalidPairs'))]}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} spellCheck={false} />
        </Form.Item>
        <Button type="primary" htmlType="submit" loading={save.isPending}>{t('common:action.save')}</Button>
      </Form>
    </Flex>
  );
}
