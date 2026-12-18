import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Empty,
  Flex,
  Form,
  Input,
  Modal,
  Popconfirm,
  Skeleton,
  Space,
  Table,
  type TableProps,
} from 'antd';
import { PlusOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ModelNameMapping } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText } from '@/lib/errors';
import {
  MODEL_MAPPINGS_QUERY_KEY,
  isBlankMappingName,
  mappingInvalidationKeys,
  modelMappingPayload,
  type ModelMappingFormValues,
  type ModelMappingPayload,
} from './model-mapping-utils';
import { SettingsCard, SettingsEllipsis, SettingsTime } from './SettingsCard';
import { SettingsErrorAlert } from './SettingsErrorAlert';

interface MappingFormModalProps {
  open: boolean;
  mapping: ModelNameMapping | null;
  pending: boolean;
  error: unknown;
  onSubmit: (payload: ModelMappingPayload) => void;
  onCancel: () => void;
}

// FR-POOL-037: create and edit share one form. The form only trims; the backend lowercases
// both sides, rejects duplicate aliases/cycles and merges routes after the write.
function MappingFormModal({
  open,
  mapping,
  pending,
  error,
  onSubmit,
  onCancel,
}: MappingFormModalProps) {
  const { t } = useTranslation(['settings', 'common']);
  const [form] = Form.useForm<ModelMappingFormValues>();
  const editing = mapping !== null;
  const mappingId = mapping?.id ?? null;

  useEffect(() => {
    if (!open) return;
    if (mapping) {
      form.setFieldsValue({ alias: mapping.alias, target: mapping.target });
    } else {
      form.resetFields();
    }
    // Re-initialise only when the modal opens for a different record; a list
    // refetch while editing must not discard the operator's input.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, mappingId, form]);

  // FR-POOL-037: whitespace-only names are rejected before the request is sent.
  const trimmedRequired = (message: string) => ({
    validator: async (_rule: unknown, value: string | undefined) => {
      if (isBlankMappingName(value)) throw new Error(message);
    },
  });

  const handleFinish = (values: ModelMappingFormValues) => {
    onSubmit(modelMappingPayload(values));
  };

  return (
    <Modal
      open={open}
      title={editing ? t('mappings.form.editTitle') : t('mappings.form.createTitle')}
      onCancel={onCancel}
      width={560}
      forceRender
      maskClosable={!pending}
      keyboard={!pending}
      closable={!pending}
      footer={
        <Space>
          <Button onClick={onCancel} disabled={pending}>
            {t('common:action.cancel')}
          </Button>
          <Button type="primary" loading={pending} disabled={pending} onClick={() => form.submit()}>
            {editing ? t('common:action.save') : t('common:action.create')}
          </Button>
        </Space>
      }
    >
      <Form<ModelMappingFormValues>
        form={form}
        layout="vertical"
        onFinish={handleFinish}
        disabled={pending}
        scrollToFirstError
      >
        {error ? (
          <Form.Item>
            <SettingsErrorAlert error={error} title={t('mappings.saveFailed')} />
          </Form.Item>
        ) : null}
        <Form.Item
          label={t('mappings.form.aliasLabel')}
          name="alias"
          extra={t('mappings.form.aliasHelp')}
          rules={[trimmedRequired(t('mappings.form.aliasRequired'))]}
        >
          <Input
            autoComplete="off"
            spellCheck={false}
            placeholder={t('mappings.form.aliasPlaceholder')}
          />
        </Form.Item>
        <Form.Item
          label={t('mappings.form.targetLabel')}
          name="target"
          extra={t('mappings.form.targetHelp')}
          rules={[trimmedRequired(t('mappings.form.targetRequired'))]}
        >
          <Input
            autoComplete="off"
            spellCheck={false}
            placeholder={t('mappings.form.targetPlaceholder')}
          />
        </Form.Item>
      </Form>
    </Modal>
  );
}

// FR-UI-020 / FR-POOL-036/037: display and maintain alias -> canonical model name mappings.
export function ModelMappingsCard() {
  const { t, i18n } = useTranslation(['settings', 'common']);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const locale = i18n.language === 'en-US' ? 'en-US' : 'zh-CN';
  const [modalOpen, setModalOpen] = useState(false);
  const [editingMapping, setEditingMapping] = useState<ModelNameMapping | null>(null);

  const mappingsQuery = useQuery({
    queryKey: MODEL_MAPPINGS_QUERY_KEY,
    queryFn: api.modelMappings,
  });
  const data = mappingsQuery.data;

  const refreshDerived = () => {
    for (const queryKey of mappingInvalidationKeys()) {
      void queryClient.invalidateQueries({ queryKey });
    }
  };

  const saveMutation = useMutation<ModelNameMapping, unknown, ModelMappingPayload>({
    mutationFn: (payload) =>
      editingMapping
        ? api.updateModelMapping(editingMapping.id, payload)
        : api.createModelMapping(payload),
    onSuccess: () => {
      void message.success(
        editingMapping ? t('mappings.updateSuccess') : t('mappings.createSuccess'),
      );
      refreshDerived();
      setModalOpen(false);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (mapping: ModelNameMapping) => api.deleteModelMapping(mapping.id),
    onSuccess: (_result, mapping) => {
      void message.success(t('mappings.deleteSuccess', { alias: mapping.alias }));
      refreshDerived();
    },
    onError: (deleteError) => {
      void message.error(errorText(deleteError));
    },
  });
  const deletingId = deleteMutation.isPending ? deleteMutation.variables?.id ?? null : null;

  const openCreate = () => {
    saveMutation.reset();
    setEditingMapping(null);
    setModalOpen(true);
  };

  const openEdit = (mapping: ModelNameMapping) => {
    saveMutation.reset();
    setEditingMapping(mapping);
    setModalOpen(true);
  };

  const closeModal = () => {
    if (saveMutation.isPending) return;
    setModalOpen(false);
  };

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: MODEL_MAPPINGS_QUERY_KEY });
  };

  const columns: TableProps<ModelNameMapping>['columns'] = [
    {
      title: t('mappings.columns.alias'),
      dataIndex: 'alias',
      key: 'alias',
      render: (alias: string) => <SettingsEllipsis text={alias} />,
    },
    {
      title: t('mappings.columns.target'),
      dataIndex: 'target',
      key: 'target',
      render: (target: string) => <SettingsEllipsis text={target} />,
    },
    {
      title: t('common:field.updatedAt'),
      dataIndex: 'updatedAt',
      key: 'updatedAt',
      render: (value: string) => <SettingsTime value={value} timeZone={timeZone} />,
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      render: (_value, mapping) => (
        <Space wrap size="small">
          <Button
            type="link"
            size="small"
            disabled={deleteMutation.isPending}
            onClick={() => openEdit(mapping)}
          >
            {t('common:action.edit')}
          </Button>
          <Popconfirm
            title={t('mappings.deleteConfirmTitle')}
            description={t('mappings.deleteConfirmDescription', {
              alias: mapping.alias,
              target: mapping.target,
            })}
            okText={t('common:action.delete')}
            cancelText={t('common:action.cancel')}
            okButtonProps={{ danger: true }}
            disabled={deleteMutation.isPending}
            onConfirm={() => deleteMutation.mutate(mapping)}
          >
            <Button
              type="link"
              size="small"
              danger
              loading={deletingId === mapping.id}
              disabled={deleteMutation.isPending}
            >
              {t('common:action.delete')}
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  const rules = [
    t('mappings.ruleNormalize'),
    t('mappings.ruleChaining'),
    t('mappings.ruleUpstream'),
    t('mappings.ruleMerge'),
    t('mappings.ruleLedger'),
  ];

  return (
    <SettingsCard
      title={t('mappings.title')}
      description={t('mappings.description')}
      extra={
        <Flex gap="small" wrap>
          <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreate}>
            {t('mappings.createAction')}
          </Button>
          <Button
            size="small"
            onClick={refresh}
            loading={mappingsQuery.isFetching}
            disabled={mappingsQuery.isFetching}
          >
            {t('common:action.refresh')}
          </Button>
        </Flex>
      }
    >
      <Flex vertical gap="small">
        <Alert
          type="info"
          showIcon
          message={t('mappings.rulesTitle')}
          description={
            <Flex vertical gap="small">
              {rules.map((rule) => (
                <span key={rule} className="mh-dp-secondary">
                  {rule}
                </span>
              ))}
            </Flex>
          }
        />
        {mappingsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 4 }} />
        ) : mappingsQuery.isError && !data ? (
          <SettingsErrorAlert
            error={mappingsQuery.error}
            onRetry={() => void mappingsQuery.refetch()}
            retrying={mappingsQuery.isFetching}
          />
        ) : data ? (
          <>
            {mappingsQuery.isError ? (
              <SettingsErrorAlert
                error={mappingsQuery.error}
                onRetry={() => void mappingsQuery.refetch()}
                retrying={mappingsQuery.isFetching}
              />
            ) : null}
            {data.items.length === 0 ? (
              <Empty description={t('mappings.empty')} />
            ) : (
              <div className="mh-dp-table">
                <Table<ModelNameMapping>
                  rowKey="id"
                  size="small"
                  columns={columns}
                  dataSource={data.items}
                  pagination={false}
                  scroll={{ x: 'max-content' }}
                />
              </div>
            )}
          </>
        ) : (
          <Empty description={t('common:state.emptyTitle')} />
        )}
      </Flex>
      <MappingFormModal
        open={modalOpen}
        mapping={editingMapping}
        pending={saveMutation.isPending}
        error={saveMutation.error}
        onSubmit={(payload) => saveMutation.mutate(payload)}
        onCancel={closeModal}
      />
    </SettingsCard>
  );
}
