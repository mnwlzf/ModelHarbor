import { useEffect } from 'react';
import {
  Alert,
  App,
  Button,
  Checkbox,
  DatePicker,
  Form,
  Input,
  InputNumber,
  Modal,
  Space,
  Switch,
  Typography,
} from 'antd';
import type { Dayjs } from 'dayjs';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { UpstreamToken } from '@/api/types';
import { formatDateTime, formatUsdValue } from '@/lib/format';
import { useRuntime } from '@/app/runtime';
import {
  buildTokenEditPayload,
  tokenUpstreamBound,
  tokenUpstreamWritable,
} from './management-display';
import { ErrorAlert, invalidateUpstreamSurface, upstreamLocale } from './shared';

interface TokenFormValues {
  name: string;
  credential?: string;
  enabled: boolean;
  isDefault?: boolean;
  quota?: number | null;
  changeExpiry?: boolean;
  expiresAt?: Dayjs | null;
}

interface TokenFormModalProps {
  open: boolean;
  accountId: number;
  platform: string;
  token: UpstreamToken | null;
  onClose: () => void;
}

// FR-UP-026/027/033: creating an upstream key locally requires a credential; snapshot
// imports use the group creator instead. Editing a bound key writes name/enabled/quota/
// expiry back upstream first (quota and expiry only exist upstream), while an unbound
// key is local-only and states why quota/expiry are read-only.
export function TokenFormModal({ open, accountId, platform, token, onClose }: TokenFormModalProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<TokenFormValues>();
  const editing = token !== null;
  const bound = token !== null && tokenUpstreamBound(token);
  const writable = token !== null && tokenUpstreamWritable(token, platform);
  const changeExpiry = Form.useWatch('changeExpiry', form) ?? false;

  const saveMutation = useMutation({
    mutationFn: async (values: TokenFormValues) => {
      if (token) {
        const payload = buildTokenEditPayload({
          name: values.name,
          bound: writable,
          currentEnabled: token.enabled,
          enabled: values.enabled,
          credential: values.credential,
          quota: values.quota,
          changeExpiry: values.changeExpiry === true,
          expiresAt: values.expiresAt ? values.expiresAt.toISOString() : null,
        });
        return api.updateToken(token.id, payload);
      }
      return api.createToken(accountId, {
        name: values.name.trim(),
        credential: (values.credential ?? '').trim(),
        enabled: values.enabled,
        isDefault: values.isDefault,
      });
    },
    onSuccess: (result) => {
      const synced = 'upstreamSynced' in result ? result.upstreamSynced : undefined;
      invalidateUpstreamSurface(queryClient, accountId);
      if (editing) {
        if (synced === true) message.success(t('token.form.writebackSynced'));
        else if (synced === false) message.warning(t('token.form.writebackLocalOnly'), 8);
        else message.success(t('common:message.saved'));
      } else {
        message.success(t('common:message.created'));
      }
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
        quota: null,
        changeExpiry: false,
        expiresAt: null,
      });
    } else {
      form.setFieldsValue({
        name: '',
        credential: '',
        enabled: true,
        isDefault: false,
        quota: null,
        changeExpiry: false,
        expiresAt: null,
      });
    }
    // Re-initialise only when the modal opens for a different record.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, tokenId, form]);

  const pending = saveMutation.isPending;
  const handleCancel = () => {
    if (pending) return;
    onClose();
  };

  const currentQuotaText = token
    ? t('token.form.currentQuota', {
        quota: formatUsdValue(token.quota, locale),
        used: formatUsdValue(token.quotaUsed, locale),
      })
    : '';
  const currentExpiryText = token
    ? t('token.form.currentExpiresAt', {
        value: formatDateTime(token.upstreamExpiresAt, locale, timeZone),
      })
    : '';

  const expiryExtra = !writable ? (
    <Typography.Text type="secondary">{t('token.form.expiresAtReadonlyHint')}</Typography.Text>
  ) : changeExpiry ? (
    <Space direction="vertical" size={2}>
      <Typography.Text type="secondary">{t('token.form.expiresAtHint')}</Typography.Text>
      <Typography.Text type="secondary">{currentExpiryText}</Typography.Text>
    </Space>
  ) : (
    <Space direction="vertical" size={2}>
      <Typography.Text type="secondary">{t('token.form.expiryUncheckedHint')}</Typography.Text>
      <Typography.Text type="secondary">{currentExpiryText}</Typography.Text>
    </Space>
  );

  const quotaExtra = writable ? (
    <Space direction="vertical" size={2}>
      <Typography.Text type="secondary">{t('token.form.quotaHint')}</Typography.Text>
      <Typography.Text type="secondary">{currentQuotaText}</Typography.Text>
    </Space>
  ) : (
    <Typography.Text type="secondary">{t('token.form.quotaReadonlyHint')}</Typography.Text>
  );

  return (
    <Modal
      open={open}
      title={editing ? t('token.form.editTitle') : t('token.form.createTitle')}
      onCancel={handleCancel}
      width={640}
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
        {editing ? (
          <Form.Item>
            <Alert
              type={bound ? 'info' : 'warning'}
              showIcon
              message={writable ? t('token.form.editUpstreamNote') : t('token.form.editUnboundNote')}
            />
          </Form.Item>
        ) : null}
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
        {editing ? (
          bound ? (
            <Form.Item>
              <Alert type="info" showIcon message={t('token.form.credentialBoundHint')} />
            </Form.Item>
          ) : (
            <Form.Item
              label={t('token.form.credentialLabel')}
              name="credential"
              extra={t('token.form.credentialLocalHint')}
            >
              <Input.TextArea
                autoComplete="off"
                autoSize={{ minRows: 2, maxRows: 5 }}
                placeholder={t('token.form.credentialPlaceholderEdit')}
              />
            </Form.Item>
          )
        ) : (
          <Form.Item
            label={t('token.form.credentialLabel')}
            name="credential"
            extra={t('token.form.credentialNote')}
            rules={[
              { required: true, whitespace: true, message: t('token.form.credentialRequired') },
            ]}
          >
            <Input.TextArea
              autoComplete="off"
              autoSize={{ minRows: 2, maxRows: 5 }}
              placeholder={t('token.form.credentialPlaceholderCreate')}
            />
          </Form.Item>
        )}
        <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
        {editing ? (
          <>
            <Form.Item
              label={t('token.form.quotaLabel')}
              name="quota"
              extra={quotaExtra}
            >
              <InputNumber
                min={0}
                step={0.01}
                disabled={!writable}
                placeholder={writable ? t('token.form.quotaPlaceholder') : t('token.form.quotaReadonlyHint')}
              />
            </Form.Item>
            <Form.Item name="changeExpiry" valuePropName="checked">
              <Checkbox disabled={!writable}>{t('token.form.expiryChangeLabel')}</Checkbox>
            </Form.Item>
            <Form.Item
              label={t('token.form.expiresAtLabel')}
              name="expiresAt"
              extra={expiryExtra}
            >
              <DatePicker
                showTime
                allowClear
                disabled={!writable || !changeExpiry}
                placeholder={t('token.form.expiresAtPlaceholder')}
              />
            </Form.Item>
          </>
        ) : (
          <Form.Item
            label={t('token.form.defaultLabel')}
            name="isDefault"
            valuePropName="checked"
            extra={t('token.form.defaultNote')}
          >
            <Switch />
          </Form.Item>
        )}
        {editing ? (
          <Typography.Text type="secondary">{t('token.form.writebackNote')}</Typography.Text>
        ) : null}
      </Form>
    </Modal>
  );
}
