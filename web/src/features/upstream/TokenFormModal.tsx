import { useEffect } from 'react';
import { App, Button, Form, Input, Modal, Space, Switch } from 'antd';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { UpstreamToken } from '@/api/types';
import { ErrorAlert, upstreamQueryKeys } from './shared';

interface TokenFormValues {
  name: string;
  credential?: string;
  enabled: boolean;
  isDefault?: boolean;
}

interface TokenFormModalProps {
  open: boolean;
  accountId: number;
  token: UpstreamToken | null;
  onClose: () => void;
}

// FR-UP-026/027: creating an upstream key requires a credential; editing keeps
// the stored credential when the field is left empty.
export function TokenFormModal({ open, accountId, token, onClose }: TokenFormModalProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<TokenFormValues>();
  const editing = token !== null;

  const saveMutation = useMutation({
    mutationFn: (values: TokenFormValues) => {
      const credential = values.credential?.trim() ?? '';
      if (token) {
        return api.updateToken(token.id, {
          name: values.name.trim(),
          enabled: values.enabled,
          credential: credential ? credential : undefined,
        });
      }
      return api.createToken(accountId, {
        name: values.name.trim(),
        credential,
        enabled: values.enabled,
        isDefault: values.isDefault,
      });
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.accountTokens(accountId) });
      message.success(editing ? t('common:message.saved') : t('common:message.created'));
      onClose();
    },
  });

  const tokenId = token?.id ?? null;
  useEffect(() => {
    if (!open) return;
    saveMutation.reset();
    if (token) {
      form.setFieldsValue({
        name: token.name,
        credential: '',
        enabled: token.enabled,
        isDefault: token.isDefault,
      });
    } else {
      form.setFieldsValue({ name: '', credential: '', enabled: true, isDefault: false });
    }
    // Re-initialise only when the modal opens for a different record.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, tokenId, form]);

  const pending = saveMutation.isPending;
  const handleCancel = () => {
    if (pending) return;
    onClose();
  };

  return (
    <Modal
      open={open}
      title={editing ? t('token.form.editTitle') : t('token.form.createTitle')}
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
      <Form<TokenFormValues> form={form} layout="vertical" onFinish={(values) => saveMutation.mutate(values)}>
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
          <Input autoComplete="off" placeholder={t('token.form.namePlaceholder')} />
        </Form.Item>
        <Form.Item
          label={t('token.form.credentialLabel')}
          name="credential"
          extra={t('token.form.credentialNote')}
          rules={
            editing
              ? []
              : [{ required: true, whitespace: true, message: t('token.form.credentialRequired') }]
          }
        >
          <Input.TextArea
            autoComplete="off"
            autoSize={{ minRows: 2, maxRows: 5 }}
            placeholder={
              editing
                ? t('token.form.credentialPlaceholderEdit')
                : t('token.form.credentialPlaceholderCreate')
            }
          />
        </Form.Item>
        <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
        {editing ? null : (
          <Form.Item
            label={t('token.form.defaultLabel')}
            name="isDefault"
            valuePropName="checked"
            extra={t('token.form.defaultNote')}
          >
            <Switch />
          </Form.Item>
        )}
      </Form>
    </Modal>
  );
}
