import { useEffect } from 'react';
import { Alert, App, Button, Input, Modal, Skeleton, Space } from 'antd';
import { CopyOutlined } from '@ant-design/icons';
import { useMutation } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { UpstreamToken } from '@/api/types';
import { errorToastText } from './shared';

interface TokenSecretModalProps {
  token: UpstreamToken | null;
  onClose: () => void;
}

// FR-UP-027: the secret is fetched on demand and shown once; closing the modal drops
// it from memory, so the list never carries credentials.
export function TokenSecretModal({ token, onClose }: TokenSecretModalProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();

  const secretMutation = useMutation({
    mutationFn: (tokenId: number) => api.tokenSecret(tokenId),
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const open = token !== null;
  const tokenId = token?.id ?? null;

  // Fetch once per opened token; closing resets so the secret never lingers.
  useEffect(() => {
    if (!open || tokenId === null) return;
    secretMutation.mutate(tokenId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, tokenId]);

  const close = () => {
    secretMutation.reset();
    onClose();
  };

  const copySecret = async () => {
    const secret = secretMutation.data?.secret;
    if (!secret) return;
    try {
      await navigator.clipboard.writeText(secret);
      message.success(t('common:message.copied'));
    } catch {
      message.error(t('token.secret.copyFailed'));
    }
  };

  return (
    <Modal
      open={open}
      title={t('token.secret.title', { name: token?.name ?? '' })}
      onCancel={close}
      width={680}
      maskClosable={false}
      destroyOnHidden
      footer={<Button onClick={close}>{t('common:action.close')}</Button>}
    >
      <Space direction="vertical" size="middle">
        <Alert type="warning" showIcon message={t('token.secret.once')} />
        {secretMutation.data?.secret ? (
          <>
            <Input.TextArea
              readOnly
              autoSize={{ minRows: 1, maxRows: 6 }}
              value={secretMutation.data.secret}
              aria-label={t('token.secret.label')}
            />
            <Button icon={<CopyOutlined />} onClick={copySecret}>
              {t('common:action.copy')}
            </Button>
          </>
        ) : (
          <Skeleton active />
        )}
      </Space>
    </Modal>
  );
}
