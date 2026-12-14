import { useEffect } from 'react';
import { Alert, App, Button, Form, Input, Modal, Space, Switch } from 'antd';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account } from '@/api/types';
import { ErrorAlert, upstreamQueryKeys } from './shared';

interface AccountFormValues {
  name: string;
  credential?: string;
  enabled: boolean;
}

interface AccountFormModalProps {
  open: boolean;
  siteId: number;
  account: Account | null;
  onClose: () => void;
}

// FR-UP-009/010/021: M0 only creates local account records with an encrypted
// management credential. Session verification is M1 and is never faked here.
export function AccountFormModal({ open, siteId, account, onClose }: AccountFormModalProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<AccountFormValues>();
  const editing = account !== null;

  const saveMutation = useMutation({
    mutationFn: (values: AccountFormValues) => {
      const credential = values.credential?.trim();
      const input = {
        name: values.name.trim(),
        enabled: values.enabled,
        credential: credential ? credential : undefined,
      };
      return account ? api.updateAccount(account.id, input) : api.createAccount(siteId, input);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.siteAccounts(siteId) });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
      message.success(account ? t('common:message.saved') : t('common:message.created'));
      onClose();
    },
  });

  const accountId = account?.id ?? null;
  useEffect(() => {
    if (!open) return;
    saveMutation.reset();
    if (account) {
      form.setFieldsValue({ name: account.name, credential: '', enabled: account.enabled });
    } else {
      form.setFieldsValue({ name: '', credential: '', enabled: true });
    }
    // Re-initialise only when the modal opens for a different record.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, accountId, form]);

  const pending = saveMutation.isPending;
  const handleCancel = () => {
    if (pending) return;
    onClose();
  };

  return (
    <Modal
      open={open}
      title={editing ? t('account.form.editTitle') : t('account.form.createTitle')}
      onCancel={handleCancel}
      width={600}
      forceRender
      maskClosable={!pending}
      keyboard={!pending}
      closable={!pending}
      footer={
        <Space>
          <Button onClick={handleCancel} disabled={pending}>
            {t('common:action.cancel')}
          </Button>
          <Button type="primary" loading={pending} disabled={pending} onClick={() => form.submit()}>
            {editing ? t('common:action.save') : t('common:action.create')}
          </Button>
        </Space>
      }
    >
      <Form<AccountFormValues> form={form} layout="vertical" onFinish={(values) => saveMutation.mutate(values)}>
        <Form.Item>
          <Alert type="warning" showIcon message={t('account.verifyUnavailable')} />
        </Form.Item>
        {saveMutation.error ? (
          <Form.Item>
            <ErrorAlert error={saveMutation.error} title={t('common:message.operationFailed')} />
          </Form.Item>
        ) : null}
        <Form.Item
          label={t('common:field.name')}
          name="name"
          rules={[{ required: true, whitespace: true, message: t('common:validation.name') }]}
        >
          <Input autoComplete="off" placeholder={t('account.form.namePlaceholder')} />
        </Form.Item>
        <Form.Item
          label={t('account.form.credentialLabel')}
          name="credential"
          extra={editing ? t('account.form.credentialEditHint') : t('account.form.credentialCreateHint')}
        >
          <Input.TextArea
            autoComplete="off"
            autoSize={{ minRows: 2, maxRows: 5 }}
            placeholder={
              editing
                ? t('account.form.credentialPlaceholderEdit')
                : t('account.form.credentialPlaceholderCreate')
            }
          />
        </Form.Item>
        <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}
