import { useEffect } from 'react';
import { Alert, App, Button, Form, Input, Modal, Select, Space, Switch, Typography } from 'antd';
import { ThunderboltOutlined } from '@ant-design/icons';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site } from '@/api/types';
import { upstreamPlatforms, upstreamQueryKeys, ErrorAlert } from './shared';

interface SiteFormValues {
  name: string;
  platform: string;
  baseUrl: string;
  enabled: boolean;
}

interface SiteFormModalProps {
  open: boolean;
  site: Site | null;
  onClose: () => void;
}

// FR-UP-001/003/004: create and edit share one form. Platform is immutable and
// the base URL is locked once accounts exist (FR-UP-003).
export function SiteFormModal({ open, site, onClose }: SiteFormModalProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<SiteFormValues>();
  const watchedBaseUrl = Form.useWatch('baseUrl', form);
  const editing = site !== null;

  const saveMutation = useMutation({
    mutationFn: (values: SiteFormValues) =>
      site
        ? api.updateSite(site.id, {
            name: values.name,
            platform: site.platform,
            baseUrl: values.baseUrl,
            enabled: values.enabled,
          })
        : api.createSite(values),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
      message.success(site ? t('common:message.saved') : t('common:message.created'));
      onClose();
    },
  });

  const detectMutation = useMutation({
    mutationFn: (baseUrl: string) => api.detectPlatform(baseUrl),
    onSuccess: (result) => {
      if (result.platform === 'sub2api' || result.platform === 'new-api') {
        form.setFieldValue('platform', result.platform);
        message.success(t('site.detect.found', { platform: result.platform }));
      } else {
        // The backend returns raw reasons; only the localised summary is shown.
        message.warning(t('site.detect.unknown'));
      }
    },
  });

  const editingId = site?.id ?? null;
  useEffect(() => {
    if (!open) return;
    saveMutation.reset();
    detectMutation.reset();
    if (site) {
      form.setFieldsValue({
        name: site.name,
        platform: site.platform,
        baseUrl: site.baseUrl,
        enabled: site.enabled,
      });
    } else {
      form.setFieldsValue({ name: '', platform: 'sub2api', baseUrl: '', enabled: true });
    }
    // Re-initialise only when the modal opens for a different record; a list
    // refetch while editing must not discard the operator's input.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, editingId, form]);

  const baseUrlBound = editing && (site?.accounts ?? 0) > 0;
  const pending = saveMutation.isPending;

  const validateBaseUrl = async (_rule: unknown, value: string | undefined) => {
    const raw = value?.trim();
    if (!raw) throw new Error(t('site.form.baseUrlInvalid'));
    let parsed: URL;
    try {
      parsed = new URL(raw);
    } catch {
      throw new Error(t('site.form.baseUrlInvalid'));
    }
    if (
      (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') ||
      parsed.username ||
      parsed.password ||
      parsed.search ||
      parsed.hash
    ) {
      throw new Error(t('site.form.baseUrlInvalid'));
    }
  };

  const handleDetect = async () => {
    try {
      const values = await form.validateFields(['baseUrl']);
      const url = values.baseUrl?.trim();
      if (url) detectMutation.mutate(url);
    } catch {
      // Field-level validation already renders the localised message.
    }
  };

  const handleFinish = (values: SiteFormValues) => {
    saveMutation.mutate({
      name: values.name.trim(),
      platform: values.platform,
      baseUrl: baseUrlBound ? (site?.baseUrl ?? values.baseUrl) : values.baseUrl.trim(),
      enabled: values.enabled,
    });
  };

  const handleCancel = () => {
    if (pending) return;
    onClose();
  };

  return (
    <Modal
      open={open}
      title={editing ? t('site.form.editTitle') : t('site.form.createTitle')}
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
      <Form<SiteFormValues> form={form} layout="vertical" onFinish={handleFinish} scrollToFirstError>
        {editing ? (
          <Form.Item>
            <Alert type="info" showIcon message={t('site.form.editNotice')} />
          </Form.Item>
        ) : null}
        {baseUrlBound ? (
          <Form.Item>
            <Alert type="warning" showIcon message={t('site.form.baseUrlBound')} />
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
          <Input autoComplete="off" placeholder={t('site.form.namePlaceholder')} />
        </Form.Item>
        <Form.Item
          label={t('site.form.platform')}
          name="platform"
          rules={[{ required: true, message: t('common:validation.required') }]}
        >
          <Select
            disabled={editing}
            options={upstreamPlatforms.map((platform) => ({ value: platform, label: platform }))}
          />
        </Form.Item>
        <Form.Item
          label={t('site.form.baseUrl')}
          name="baseUrl"
          rules={[
            { required: true, message: t('common:validation.required') },
            { validator: validateBaseUrl },
          ]}
        >
          <Input
            autoComplete="off"
            disabled={baseUrlBound}
            placeholder={t('site.form.baseUrlPlaceholder')}
          />
        </Form.Item>
        {editing ? null : (
          <>
            <Form.Item>
              <Space wrap>
                <Button
                  htmlType="button"
                  icon={<ThunderboltOutlined />}
                  loading={detectMutation.isPending}
                  disabled={!watchedBaseUrl?.trim() || detectMutation.isPending}
                  onClick={handleDetect}
                >
                  {t('site.form.detectAction')}
                </Button>
                <Typography.Text type="secondary">{t('site.form.detectHint')}</Typography.Text>
              </Space>
            </Form.Item>
            {detectMutation.error ? (
              <Form.Item>
                <ErrorAlert error={detectMutation.error} title={t('common:message.operationFailed')} />
              </Form.Item>
            ) : null}
          </>
        )}
        <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}
