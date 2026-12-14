// FR-RT-007, FR-UI-006, FR-UX-005: irreversible route deletion with typed-name confirmation.
import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Flex,
  Form,
  Input,
  Modal,
  Typography,
} from 'antd';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Route } from '@/api/types';
import { formatNumber } from '@/lib/format';
import { RequestErrorAlert } from './RequestError';
import { formatLocale, routingKeys } from './routing-utils';

interface DeleteRouteModalProps {
  route: Route;
  open: boolean;
  onCancel: () => void;
  onDeleted: () => void;
}

interface DeleteFormValues {
  confirmName: string;
}

export function DeleteRouteModal({
  route,
  open,
  onCancel,
  onDeleted,
}: DeleteRouteModalProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<DeleteFormValues>();
  const [submitError, setSubmitError] = useState<unknown>(null);

  useEffect(() => {
    if (!open) return;
    form.resetFields();
    setSubmitError(null);
  }, [form, open]);

  const mutation = useMutation({
    mutationFn: () => api.deleteRoute(route.id),
    onSuccess: async () => {
      message.success(t('routing:delete.done'));
      onDeleted();
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: routingKeys.routes() }),
        queryClient.invalidateQueries({ queryKey: ['routing', 'pools'] }),
      ]);
    },
    onError: (error) => {
      setSubmitError(error);
    },
  });

  const handleOk = async () => {
    try {
      await form.validateFields();
    } catch {
      return;
    }
    setSubmitError(null);
    mutation.mutate();
  };

  const channels = route.health?.channels ?? route.channels?.length;
  const cooling = route.health?.coolingChannels;

  return (
    <Modal
      open={open}
      onCancel={onCancel}
      onOk={() => void handleOk()}
      title={t('routing:delete.title', { name: route.name })}
      okText={t('routing:delete.confirmButton')}
      cancelText={t('common:action.cancel')}
      okButtonProps={{ danger: true, disabled: mutation.isPending }}
      cancelButtonProps={{ disabled: mutation.isPending }}
      confirmLoading={mutation.isPending}
      destroyOnHidden
      width={560}
    >
      <Flex vertical gap="middle">
        <Alert
          type="warning"
          showIcon
          message={t('routing:delete.irreversible')}
          description={
            <Flex vertical gap={4}>
              <Typography.Text>
                {t('routing:delete.impact', {
                  channels: formatNumber(channels, locale),
                  cooling: formatNumber(cooling, locale),
                })}
              </Typography.Text>
              <Typography.Text>{t('routing:delete.noRebuild')}</Typography.Text>
            </Flex>
          }
        />

        {submitError ? (
          <RequestErrorAlert
            error={submitError}
            title={t('common:message.operationFailed')}
          />
        ) : null}

        <Typography.Paragraph>
          {t('common:confirm.typeName', { name: route.name })}
        </Typography.Paragraph>

        <Form<DeleteFormValues> form={form} layout="vertical" disabled={mutation.isPending}>
          <Form.Item
            name="confirmName"
            rules={[
              { required: true, message: t('common:validation.required') },
              {
                validator: async (_rule: unknown, value: unknown) => {
                  if (!value) return;
                  if (value !== route.name) {
                    throw new Error(t('routing:delete.nameMismatch'));
                  }
                },
              },
            ]}
          >
            <Input
              autoComplete="off"
              aria-label={t('common:confirm.typeName', { name: route.name })}
              placeholder={t('common:confirm.typeNamePlaceholder')}
            />
          </Form.Item>
        </Form>
      </Flex>
    </Modal>
  );
}
