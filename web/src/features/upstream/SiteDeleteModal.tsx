import { useEffect, useState } from 'react';
import { Alert, App, Button, Input, Modal, Space, Typography } from 'antd';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site } from '@/api/types';
import { upstreamQueryKeys, ErrorAlert } from './shared';
import { DASH } from '@/lib/format';

interface SiteDeleteModalProps {
  open: boolean;
  site: Site | null;
  onClose: () => void;
  // Optional: the list page has no per-site detail state left to clean up.
  onDeleted?: (siteId: number) => void;
}

// FR-UX-005 / FR-UP-005: deleting a site cascades accounts and tokens, so the
// operator must type the exact site name and is shown the affected account count.
export function SiteDeleteModal({ open, site, onClose, onDeleted }: SiteDeleteModalProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [confirmText, setConfirmText] = useState('');

  const deleteMutation = useMutation({
    mutationFn: (siteId: number) => api.deleteSite(siteId),
    onSuccess: (_data, siteId) => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
      queryClient.invalidateQueries({ queryKey: ['site-accounts'] });
      queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
      queryClient.invalidateQueries({ queryKey: ['token-models'] });
      queryClient.invalidateQueries({ queryKey: ['token-gateway'] });
      message.success(t('common:message.deleted'));
      onDeleted?.(siteId);
      onClose();
    },
  });

  const siteId = site?.id ?? null;
  useEffect(() => {
    if (!open) return;
    setConfirmText('');
    deleteMutation.reset();
    // Only re-initialise when the modal opens for a different site.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, siteId]);

  // AGENTS §3.1: an absent count is unknown. Claiming "0 affected accounts"
  // would make an irreversible confirmation materially misleading.
  const accountCount = site?.accounts === undefined ? DASH : site.accounts;
  const pending = deleteMutation.isPending;
  const canDelete = site !== null && confirmText === site.name && !pending;

  const handleCancel = () => {
    if (pending) return;
    onClose();
  };

  return (
    <Modal
      open={open && site !== null}
      title={t('site.delete.title')}
      onCancel={handleCancel}
      width={560}
      maskClosable={!pending}
      keyboard={!pending}
      closable={!pending}
      footer={
        <Space>
          <Button onClick={handleCancel} disabled={pending}>
            {t('common:action.cancel')}
          </Button>
          <Button
            danger
            type="primary"
            loading={pending}
            disabled={!canDelete}
            onClick={() => {
              if (site) deleteMutation.mutate(site.id);
            }}
          >
            {t('common:action.delete')}
          </Button>
        </Space>
      }
    >
      {site ? (
        <Space direction="vertical" size="middle">
          <Alert
            type="error"
            showIcon
            message={t('site.delete.irreversible')}
            description={
              site.accounts === undefined
                ? t('site.delete.impactUnknown')
                : t('site.delete.impact', { count: accountCount })
            }
          />
          <Typography.Text>{t('common:confirm.typeName', { name: site.name })}</Typography.Text>
          <Input
            autoComplete="off"
            value={confirmText}
            onChange={(event) => setConfirmText(event.target.value)}
            placeholder={t('common:confirm.typeNamePlaceholder')}
            aria-label={t('common:confirm.typeName', { name: site.name })}
          />
          {deleteMutation.error ? (
            <ErrorAlert error={deleteMutation.error} title={t('common:message.operationFailed')} />
          ) : null}
        </Space>
      ) : null}
    </Modal>
  );
}
