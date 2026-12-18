import { useEffect, useState, type ReactNode } from 'react';
import { Alert, App, Button, Flex, Input, Modal, Typography } from 'antd';
import { CopyOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import { ErrorDetail } from './parts';

export type SecretKind = 'created' | 'revealed' | 'rotated';

interface SecretModalProps {
  kind: SecretKind;
  name: string;
  secret: string;
  onClose: () => void;
}

// FR-DK-001/005/006: the plaintext secret is shown once per explicit action and
// is dropped as soon as this modal closes. It is never written to a query cache
// or browser storage.
export function SecretModal({ kind, name, secret, onClose }: SecretModalProps) {
  const { t } = useTranslation(['keys', 'common']);
  const { message } = App.useApp();
  const title =
    kind === 'created'
      ? t('secret.title.created')
      : kind === 'rotated'
        ? t('secret.title.rotated')
        : t('secret.title.revealed');

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret);
      message.success(t('common:action.copied'));
    } catch {
      message.error(t('secret.copyFailed'));
    }
  };

  return (
    <Modal
      open
      title={title}
      width={560}
      maskClosable={false}
      onCancel={onClose}
      destroyOnHidden
      footer={
        <Flex justify="end" gap="small">
          <Button onClick={onClose}>{t('common:action.close')}</Button>
          <Button type="primary" icon={<CopyOutlined />} onClick={() => void copy()}>
            {t('common:action.copy')}
          </Button>
        </Flex>
      }
    >
      <Flex vertical gap="middle">
        <Typography.Text>{t('secret.forKey', { name })}</Typography.Text>
        <Alert type="warning" showIcon message={t('secret.warning')} />
        <Input.TextArea
          readOnly
          onFocus={(event) => event.target.select()}
          value={secret}
          autoSize={{ minRows: 2 }}
          autoComplete="off"
          spellCheck={false}
          aria-label={t('secret.fieldLabel')}
        />
        <Typography.Text code>{t('footer.authHint')}</Typography.Text>
        <Typography.Text type="secondary">{t('secret.hint')}</Typography.Text>
      </Flex>
    </Modal>
  );
}

interface TypedConfirmModalProps {
  open: boolean;
  title: string;
  name: string;
  confirmLabel: string;
  pending: boolean;
  error: unknown;
  children: ReactNode;
  onConfirm: () => void;
  onCancel: () => void;
}

// FR-UX-005: irreversible actions require typing the exact entity name. The
// parent supplies the concrete impact list as children.
export function TypedConfirmModal({
  open,
  title,
  name,
  confirmLabel,
  pending,
  error,
  children,
  onConfirm,
  onCancel,
}: TypedConfirmModalProps) {
  const { t } = useTranslation(['keys', 'common']);
  const [typed, setTyped] = useState('');

  useEffect(() => {
    setTyped('');
  }, [open, name]);

  const canConfirm = typed === name && !pending;

  return (
    <Modal
      open={open}
      title={title}
      width={620}
      onCancel={() => {
        if (!pending) onCancel();
      }}
      maskClosable={!pending}
      keyboard={!pending}
      closable={!pending}
      footer={
        <Flex justify="end" gap="small">
          <Button disabled={pending} onClick={onCancel}>
            {t('common:action.cancel')}
          </Button>
          <Button type="primary" danger loading={pending} disabled={!canConfirm} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </Flex>
      }
    >
      <Flex vertical gap="middle">
        {children}
        <Typography.Text>{t('common:confirm.typeName', { name })}</Typography.Text>
        <Input
          autoComplete="off"
          value={typed}
          onChange={(event) => setTyped(event.target.value)}
          placeholder={t('common:confirm.typeNamePlaceholder')}
          aria-label={t('common:confirm.typeName', { name })}
        />
        {error ? <ErrorDetail error={error} /> : null}
      </Flex>
    </Modal>
  );
}
