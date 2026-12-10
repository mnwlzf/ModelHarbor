import { Alert, App, Button, Checkbox, DatePicker, Form, Input, InputNumber, Modal, Typography } from 'antd';
import type dayjs from 'dayjs';
import { useMutation } from '@tanstack/react-query';
import { api, type AccountToken } from '../../api';

type Values = { name: string; quota?: number | null; changeExpiry: boolean; expiresAt?: dayjs.Dayjs | null };

// `upstreamEditable` reports whether this key can actually be written upstream
// (Sub2API site, enabled, account has a management credential). Quota and expiry
// live only upstream, so the backend refuses to change them otherwise; offering the
// fields anyway produced a 409 after the operator had typed a new value.
export default function KeyEditor({ token, upstreamEditable, onClose, onSaved }: { token: AccountToken; upstreamEditable: boolean; onClose: () => void; onSaved: () => void }) {
  const { message } = App.useApp();
  const [form] = Form.useForm<Values>();
  const changeExpiry = Form.useWatch('changeExpiry', form) ?? false;
  const save = useMutation({
    mutationFn: (v: Values) => {
      const body: Record<string, unknown> = { name: v.name.trim() };
      if (v.quota !== undefined && v.quota !== null) body.quota = v.quota;
      if (v.changeExpiry) body.expiresAt = v.expiresAt ? v.expiresAt.toISOString() : '';
      return api<{ ok: boolean; upstreamSynced: boolean; message: string }>(`/tokens/${token.id}`, { method: 'PUT', body: JSON.stringify(body) });
    },
    onSuccess: result => {
      message.success(result.message);
      onSaved();
    },
    onError: e => message.error(e.message),
  });
  return <Modal title={`编辑调用 Key · ${token.name}`} open onCancel={onClose} onOk={() => form.submit()} confirmLoading={save.isPending} okText="保存" cancelText="取消" destroyOnHidden>
    <Alert type="info" showIcon style={{ marginBottom: 16 }} title="保存会同步到上游站点（按站点平台执行）" description="已绑定的 Key 通过账号管理凭证按该站点平台直接修改上游；未绑定或缺少管理凭证时只改本地并给出提示。调用密钥本身不能在上游原地轮换。" />
    {!upstreamEditable && <Alert type="warning" showIcon style={{ marginBottom: 16 }} title="此 Key 无法写入上游" description="额度与到期时间只存在于上游，当前 Key 未绑定可写的上游站点或缺少管理凭证，因此只能修改本地名称。" />}
    <Form form={form} layout="vertical" onFinish={v => save.mutate(v)} initialValues={{ name: token.name, quota: null, changeExpiry: false, expiresAt: null }}>
      <Form.Item name="name" label="令牌名称" rules={[{ required: true, message: '请填写名称' }, { max: 200 }]}><Input /></Form.Item>
      <Form.Item name="quota" label="额度 USD（0 = 不限，留空不修改）" extra={upstreamEditable ? '上游额度是累计上限；此处留空表示保持原值。' : '当前不可编辑：额度只能写入上游。'}><InputNumber disabled={!upstreamEditable} min={0} max={1000000000} precision={2} style={{ width: '100%' }} placeholder={upstreamEditable ? '留空保持不变' : '不可编辑'} /></Form.Item>
      <Form.Item name="changeExpiry" valuePropName="checked"><Checkbox disabled={!upstreamEditable}>同时修改到期时间</Checkbox></Form.Item>
      <Form.Item name="expiresAt" label="到期时间" extra={!upstreamEditable ? '当前不可编辑：到期时间只能写入上游。' : changeExpiry ? '勾选后留空并保存，表示清除到期时间（上游永久有效）。' : '勾选上方选项后才能修改。'}>
        <DatePicker showTime disabled={!upstreamEditable || !changeExpiry} style={{ width: '100%' }} placeholder="选择到期时间" />
      </Form.Item>
    </Form>
    <Typography.Text type="secondary">上游拒绝或会话失效时不会修改本地记录。</Typography.Text>
  </Modal>;
}
