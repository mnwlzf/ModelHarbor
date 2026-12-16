import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  DatePicker,
  Flex,
  Form,
  Input,
  Popconfirm,
  Typography,
} from 'antd';
import type { Dayjs } from 'dayjs';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, CredentialUpdateInput, RefreshTokenOutcome, Site } from '@/api/types';
import { credentialOutcomeTone } from './management-display';
import { ErrorAlert, RefreshTokenHelp, invalidateUpstreamSurface } from './shared';

interface CredentialFormValues {
  name?: string;
  accessToken: string;
  refreshToken?: string;
  tokenExpiresAt?: Dayjs | null;
}

interface AccountCredentialCardProps {
  account: Account;
  site: Site;
}

// FR-UP-021: the upstream issues one credential set (Access Token + Refresh Token).
// Saving only an Access Token clears the old Refresh Token, so the UI warns before
// submitting and reports the tri-state outcome (stored / cleared / unchanged).
export function AccountCredentialCard({ account, site }: AccountCredentialCardProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<CredentialFormValues>();
  const [outcome, setOutcome] = useState<RefreshTokenOutcome | null>(null);
  const sub2api = site.platform === 'sub2api';
  const accessToken = Form.useWatch('accessToken', form) ?? '';
  const refreshToken = Form.useWatch('refreshToken', form) ?? '';

  const rotateMutation = useMutation({
    mutationFn: (input: CredentialUpdateInput) => api.updateAccountCredential(account.id, input),
    onSuccess: (result) => {
      setOutcome(result.refreshToken ?? 'unchanged');
      form.resetFields();
      invalidateUpstreamSurface(queryClient, account.id);
      message.success(t('management.credential.saved'));
    },
  });

  useEffect(() => {
    form.resetFields();
    rotateMutation.reset();
    setOutcome(null);
    // Reset only when the drawer switches to another account.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [account.id]);

  const dropsRenewal = sub2api && accessToken.trim() !== '' && refreshToken.trim() === '';

  const handleFinish = (values: CredentialFormValues) => {
    const input: CredentialUpdateInput = { accessToken: values.accessToken.trim() };
    const refresh = values.refreshToken?.trim() ?? '';
    if (sub2api && refresh !== '') input.refreshToken = refresh;
    if (values.tokenExpiresAt) input.tokenExpiresAt = values.tokenExpiresAt.valueOf();
    const name = values.name?.trim() ?? '';
    if (name !== '') input.name = name;
    rotateMutation.mutate(input);
  };

  const outcomeMessage =
    outcome === null
      ? ''
      : outcome === 'stored'
        ? t('management.credential.outcome.stored')
        : outcome === 'cleared'
          ? t('management.credential.outcome.cleared')
          : outcome === 'unchanged'
            ? t('management.credential.outcome.unchanged')
            : t('management.credential.outcome.unknown');
  const pending = rotateMutation.isPending;

  return (
    <Card size="small" title={t('management.credential.title')}>
      <Flex vertical gap="middle">
        <Alert
          type={sub2api ? 'info' : 'warning'}
          showIcon
          message={sub2api ? t('management.credential.notice') : t('management.credential.sub2apiOnly')}
        />
        <Form<CredentialFormValues>
          form={form}
          layout="vertical"
          onFinish={handleFinish}
          disabled={pending}
        >
          {rotateMutation.error ? (
            <Form.Item>
              <ErrorAlert error={rotateMutation.error} title={t('common:message.operationFailed')} />
            </Form.Item>
          ) : null}
          {outcome ? (
            <Form.Item>
              <Alert
                type={outcomeTone(outcome)}
                showIcon
                closable
                onClose={() => setOutcome(null)}
                message={outcomeMessage}
              />
            </Form.Item>
          ) : null}
          <Form.Item label={t('management.credential.nameLabel')} name="name">
            <Input autoComplete="off" placeholder={t('management.credential.namePlaceholder')} />
          </Form.Item>
          <Form.Item
            label={t('management.credential.accessTokenLabel')}
            name="accessToken"
            rules={[
              { required: true, whitespace: true, message: t('management.credential.accessTokenRequired') },
            ]}
          >
            <Input.Password
              autoComplete="new-password"
              placeholder={t('management.credential.accessTokenPlaceholder')}
            />
          </Form.Item>
          {sub2api ? (
            <Form.Item
              label={t('management.credential.refreshTokenLabel')}
              name="refreshToken"
              extra={<RefreshTokenHelp hint={t('management.credential.refreshTokenHint')} />}
            >
              <Input.Password
                autoComplete="new-password"
                placeholder={t('management.credential.refreshTokenPlaceholder')}
              />
            </Form.Item>
          ) : null}
          <Form.Item
            label={t('management.credential.expiresAtLabel')}
            name="tokenExpiresAt"
            extra={t('management.credential.expiresAtHint')}
          >
            <DatePicker showTime placeholder={t('management.credential.expiresAtPlaceholder')} />
          </Form.Item>
          <Form.Item>
            {dropsRenewal ? (
              <Popconfirm
                title={t('management.credential.dropRenewalTitle')}
                description={t('management.credential.dropRenewalContent')}
                okText={t('management.credential.submitAccessOnly')}
                cancelText={t('management.credential.dropRenewalBack')}
                onConfirm={() => form.submit()}
              >
                <Button type="primary" loading={pending} disabled={pending}>
                  {t('management.credential.submit')}
                </Button>
              </Popconfirm>
            ) : (
              <Button type="primary" htmlType="submit" loading={pending} disabled={pending}>
                {t('management.credential.submit')}
              </Button>
            )}
          </Form.Item>
        </Form>
        <Typography.Paragraph type="secondary">
          {t('management.credential.identityNote')}
        </Typography.Paragraph>
      </Flex>
    </Card>
  );
}

function outcomeTone(outcome: RefreshTokenOutcome): 'success' | 'warning' | 'info' {
  const tone = credentialOutcomeTone(outcome);
  return tone === 'success' || tone === 'warning' ? tone : 'info';
}
