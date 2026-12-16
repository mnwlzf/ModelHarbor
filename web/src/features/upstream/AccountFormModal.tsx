import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  DatePicker,
  Descriptions,
  Form,
  Input,
  Modal,
  Segmented,
  Space,
  Switch,
} from 'antd';
import type { Dayjs } from 'dayjs';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, SessionVerifyResult, Site } from '@/api/types';
import { DASH, formatNumber, formatUsdValue } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { ErrorAlert, RefreshTokenHelp, upstreamLocale, upstreamQueryKeys, invalidateUpstreamSurface } from './shared';

type AccessMode = 'connect' | 'local';

interface ConnectFormValues {
  name?: string;
  accessToken: string;
  refreshToken?: string;
  tokenExpiresAt?: Dayjs | null;
  skipModelFetch?: boolean;
}

interface LocalFormValues {
  name: string;
  credential?: string;
  enabled: boolean;
}

interface AccountFormModalProps {
  open: boolean;
  site: Site;
  account: Account | null;
  onClose: () => void;
}

// FR-UP-009/010/021: creation supports the managed session flow (verify -> connect ->
// initial snapshot sync) plus the legacy local record as a secondary entry. Editing
// only renames/toggles the record; the full credential set is rotated in "Sync & settings".
export function AccountFormModal({ open, site, account, onClose }: AccountFormModalProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  // FR-UP-009: the submit buttons read these mirrors instead of a `Form.useForm()`
  // instance. `onValuesChange` reports the values the rendered form actually holds,
  // so a disconnected instance can never turn "verify"/"add" into a silent no-op.
  const [connectValues, setConnectValues] = useState<ConnectFormValues>({ accessToken: '' });
  const [localValues, setLocalValues] = useState<LocalFormValues>({ name: '', enabled: true });
  const [mode, setMode] = useState<AccessMode>('local');
  const [verified, setVerified] = useState<{ token: string; profile: SessionVerifyResult } | null>(null);
  const [verifyError, setVerifyError] = useState<unknown>(null);
  const [connectError, setConnectError] = useState<unknown>(null);
  const editing = account !== null;
  const connectAvailable = site.platform === 'sub2api';

  const accessToken = connectValues.accessToken ?? '';
  const verifiedValid = verified !== null && verified.token === accessToken.trim();

  const saveMutation = useMutation({
    mutationFn: (values: LocalFormValues) => {
      const credential = values.credential?.trim();
      const input = {
        name: (values.name ?? '').trim(),
        enabled: values.enabled,
        credential: credential ? credential : undefined,
      };
      return account ? api.updateAccount(account.id, input) : api.createAccount(site.id, input);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.siteAccounts(site.id) });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
      message.success(account ? t('common:message.saved') : t('common:message.created'));
      onClose();
    },
  });

  const verifyMutation = useMutation({
    mutationFn: (token: string) => api.verifyAccount(site.id, token),
    onSuccess: (profile, token) => {
      setVerified({ token, profile });
      setVerifyError(null);
      message.success(t('account.form.verifySuccess'));
    },
    onError: (error) => {
      setVerified(null);
      setVerifyError(error);
    },
  });

  const connectMutation = useMutation({
    mutationFn: (values: ConnectFormValues) =>
      api.connectAccount(site.id, {
        name: values.name?.trim() || undefined,
        accessToken: (values.accessToken ?? '').trim(),
        refreshToken: values.refreshToken?.trim() || undefined,
        tokenExpiresAt: values.tokenExpiresAt ? values.tokenExpiresAt.valueOf() : undefined,
        skipModelFetch: values.skipModelFetch === true ? true : undefined,
      }),
    onSuccess: (result) => {
      invalidateUpstreamSurface(queryClient);
      const warning = result.warning?.trim() ?? '';
      if (warning) {
        const key = `errors:${warning}`;
        message.warning(i18n.exists(key) ? i18n.t(key) : t('account.form.connectWarning'), 8);
      } else {
        message.success(t('account.form.connectSuccess'));
      }
      if (result.sessionStatus) {
        message.info(
          t('account.form.connectSessionNote', {
            status: enumLabel('sessionStatus', result.sessionStatus),
          }),
          8,
        );
      }
      onClose();
    },
    onError: (error) => {
      setConnectError(error);
    },
  });

  const accountId = account?.id ?? null;
  useEffect(() => {
    if (!open) return;
    saveMutation.reset();
    connectMutation.reset();
    verifyMutation.reset();
    setVerified(null);
    setVerifyError(null);
    setConnectError(null);
    setMode(!account && site.platform === 'sub2api' ? 'connect' : 'local');
    if (account) {
      setLocalValues({ name: account.name, credential: '', enabled: account.enabled });
    } else {
      setLocalValues({ name: '', credential: '', enabled: true });
    }
    setConnectValues({ name: '', accessToken: '', refreshToken: '', tokenExpiresAt: null, skipModelFetch: false });
    // Re-initialise only when the modal opens for a different record.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, accountId, site.platform, site.id]);

  const pending = saveMutation.isPending || connectMutation.isPending;
  const verifying = verifyMutation.isPending;

  const handleCancel = () => {
    if (pending || verifying) return;
    onClose();
  };

  const runVerify = async (token: string): Promise<boolean> => {
    if (token === '' || pending || verifying) return false;
    setVerified(null);
    setVerifyError(null);
    setConnectError(null);
    try {
      await verifyMutation.mutateAsync(token);
      return true;
    } catch {
      // The mutation's own onError already renders the failure inline.
      return false;
    }
  };

  const submitConnect = (values: ConnectFormValues, verifiedOk: boolean) => {
    if (!verifiedOk) {
      message.warning(t('account.form.verifyFirst'));
      return;
    }
    setConnectError(null);
    connectMutation.mutate(values);
  };

  // FR-UP-009 keeps "verify, then connect", but the operator never has to discover a
  // second button: the primary action verifies on demand and only then connects, so a
  // filled-in form is always submittable (FR-UX-010 / FR-UX-004).
  const handleConnectClick = async () => {
    if (pending || verifying) return;
    const token = (connectValues.accessToken ?? '').trim();
    if (token === '') {
      message.warning(t('account.form.accessTokenRequired'));
      return;
    }
    const values = { ...connectValues, accessToken: token };
    const alreadyVerified = verified !== null && verified.token === token;
    const verifiedOk = alreadyVerified || (await runVerify(token));
    submitConnect(values, verifiedOk);
  };

  const handleVerifyClick = () => {
    if (pending || verifying) return;
    const token = (connectValues.accessToken ?? '').trim();
    if (token === '') {
      message.warning(t('account.form.accessTokenRequired'));
      return;
    }
    void runVerify(token);
  };

  const handleLocalSave = () => {
    if (pending) return;
    const name = (localValues.name ?? '').trim();
    if (name === '') {
      message.warning(t('common:validation.name'));
      return;
    }
    saveMutation.mutate({ ...localValues, name });
  };

  const footer = editing ? (
    <Space>
      <Button onClick={handleCancel} disabled={pending}>
        {t('common:action.cancel')}
      </Button>
      <Button type="primary" loading={pending} disabled={pending} onClick={handleLocalSave}>
        {t('common:action.save')}
      </Button>
    </Space>
  ) : mode === 'connect' ? (
    <Space wrap>
      <Button onClick={handleCancel} disabled={pending || verifying}>
        {t('common:action.cancel')}
      </Button>
      <Button
        onClick={handleVerifyClick}
        loading={verifying}
        disabled={pending || verifiedValid}
      >
        {t('account.form.verifyAction')}
      </Button>
      <Button
        type="primary"
        loading={pending || verifying}
        disabled={pending || verifying}
        onClick={handleConnectClick}
      >
        {t('account.form.connectAction')}
      </Button>
    </Space>
  ) : (
    <Space>
      <Button onClick={handleCancel} disabled={pending}>
        {t('common:action.cancel')}
      </Button>
      <Button type="primary" loading={pending} disabled={pending} onClick={handleLocalSave}>
        {t('common:action.create')}
      </Button>
    </Space>
  );

  const verifyErrorAlert = verifyError ? (
    <Form.Item>
      <ErrorAlert error={verifyError} title={t('account.form.verifyFailed')} />
    </Form.Item>
  ) : null;
  const connectErrorAlert = connectError ? (
    <Form.Item>
      <ErrorAlert error={connectError} title={t('account.form.connectFailed')} />
    </Form.Item>
  ) : null;

  return (
    <Modal
      open={open}
      title={editing ? t('account.form.editTitle') : t('account.form.createTitle')}
      onCancel={handleCancel}
      width={640}
      // Keep the footer buttons on screen when the verified profile card appears.
      styles={{ body: { maxHeight: '62vh', overflowY: 'auto' } }}
      // Remount the fields on every open so a closed modal never keeps stale input.
      destroyOnHidden
      maskClosable={!pending && !verifying}
      keyboard={!pending && !verifying}
      closable={!pending && !verifying}
      footer={footer}
    >
      {!editing && connectAvailable ? (
        <Form.Item label={t('account.form.modeLabel')}>
          <Segmented<AccessMode>
            value={mode}
            disabled={pending || verifying}
            onChange={(value) => setMode(value)}
            options={[
              { value: 'connect', label: t('account.form.modeConnect') },
              { value: 'local', label: t('account.form.modeLocal') },
            ]}
          />
        </Form.Item>
      ) : null}

      {!editing && mode === 'connect' ? (
        <Form<ConnectFormValues>
          layout="vertical"
          scrollToFirstError
          onValuesChange={(changed, allValues) => {
            // `allValues` comes from the form the user is actually typing into.
            setConnectValues(allValues as ConnectFormValues);
            if ('accessToken' in changed) {
              setVerifyError(null);
              setConnectError(null);
              if (verified && verified.token !== String(changed.accessToken ?? '').trim()) setVerified(null);
            }
          }}
        >
          <Form.Item>
            <Alert type="info" showIcon message={t('account.form.connectHint')} />
          </Form.Item>
          {verifyErrorAlert}
          {connectErrorAlert}
          {verified && verifiedValid ? (
            <Form.Item>
              <Alert
                type="success"
                showIcon
                message={t('account.form.verifiedTitle')}
                description={
                  <Descriptions
                    size="small"
                    column={2}
                    items={[
                      {
                        key: 'user',
                        label: t('account.form.verifiedUser'),
                        children: verified.profile.username || DASH,
                      },
                      {
                        key: 'id',
                        label: t('account.form.verifiedId'),
                        children: formatNumber(verified.profile.id, locale),
                      },
                      {
                        key: 'balance',
                        label: t('account.form.verifiedBalance'),
                        children: formatUsdValue(verified.profile.balance, locale),
                      },
                      {
                        key: 'status',
                        label: t('account.form.verifiedStatus'),
                        children: enumLabel('upstreamStatus', verified.profile.status),
                      },
                    ]}
                  />
                }
              />
            </Form.Item>
          ) : null}
          <Form.Item label={t('account.form.nameOptionalLabel')} name="name">
            <Input autoComplete="off" placeholder={t('account.form.namePlaceholder')} />
          </Form.Item>
          <Form.Item
            label={t('account.form.accessTokenLabel')}
            name="accessToken"
            extra={t('account.form.accessTokenHint')}
            rules={[
              { required: true, whitespace: true, message: t('account.form.accessTokenRequired') },
            ]}
          >
            <Input.Password autoComplete="new-password" placeholder={t('account.form.accessTokenPlaceholder')} />
          </Form.Item>
          <Form.Item
            label={t('account.form.refreshTokenLabel')}
            name="refreshToken"
            extra={<RefreshTokenHelp hint={t('account.form.refreshTokenHint')} />}
          >
            <Input.Password autoComplete="new-password" placeholder={t('account.form.refreshTokenPlaceholder')} />
          </Form.Item>
          <Form.Item
            label={t('account.form.expiresAtLabel')}
            name="tokenExpiresAt"
            extra={t('account.form.expiresAtHint')}
          >
            <DatePicker showTime placeholder={t('account.form.expiresAtPlaceholder')} />
          </Form.Item>
          <Form.Item
            label={t('account.form.skipModelFetchLabel')}
            name="skipModelFetch"
            valuePropName="checked"
            extra={t('account.form.skipModelFetchHint')}
          >
            <Switch />
          </Form.Item>
        </Form>
      ) : (
        <Form<LocalFormValues>
          layout="vertical"
          scrollToFirstError
          initialValues={{
            name: account?.name ?? '',
            credential: '',
            enabled: account?.enabled ?? true,
          }}
          onValuesChange={(_changed, allValues) => setLocalValues(allValues as LocalFormValues)}
        >
          {editing ? (
            <Form.Item>
              <Alert type="info" showIcon message={t('account.form.editCredentialHint')} />
            </Form.Item>
          ) : (
            <Form.Item>
              <Alert type="warning" showIcon message={t('account.form.localNotice')} />
            </Form.Item>
          )}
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
          {editing ? null : (
            <Form.Item
              label={t('account.form.credentialLabel')}
              name="credential"
              extra={t('account.form.credentialCreateHint')}
            >
              <Input.TextArea
                autoComplete="off"
                autoSize={{ minRows: 2, maxRows: 5 }}
                placeholder={t('account.form.credentialPlaceholderCreate')}
              />
            </Form.Item>
          )}
          <Form.Item label={t('common:field.enabled')} name="enabled" valuePropName="checked">
            <Switch />
          </Form.Item>
        </Form>
      )}
    </Modal>
  );
}
