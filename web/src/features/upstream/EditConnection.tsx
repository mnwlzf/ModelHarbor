import { App, Form, Input, Modal } from 'antd';
import { useEffect } from 'react';
import { useMutation } from '@tanstack/react-query';
import { api, type Account, type Site } from '../../api';

export default function EditConnection({ value, onClose, onSaved }: { value: Site | Account; onClose: () => void; onSaved: () => void }) {
 const { message } = App.useApp(); const [form] = Form.useForm(); const site = 'baseUrl' in value;
 useEffect(() => { form.setFieldsValue(site ? { name: value.name, baseUrl: value.baseUrl } : { name: value.name }); }, [form, value, site]);
 const save = useMutation({ mutationFn: (v: Record<string, unknown>) => api(site ? `/sites/${value.id}` : `/accounts/${value.id}`, { method: 'PUT', body: JSON.stringify(v) }), onSuccess: () => { message.success('已保存'); onSaved(); }, onError: e => message.error(e.message) });
 return <Modal title={site ? '编辑站点' : '编辑账号'} open onCancel={onClose} onOk={() => form.submit()} confirmLoading={save.isPending} okText="保存" destroyOnHidden>
   <Form form={form} layout="vertical" onFinish={v => save.mutate(v)}>
    <Form.Item name="name" label={site ? '站点名称' : '账号名称'} rules={[{ required: true, message: '请填写名称' }, { max: 200 }]}><Input /></Form.Item>
    {site && <Form.Item name="baseUrl" label="站点根地址" rules={[{ required: true, type: 'url', message: '请输入 HTTP(S) 地址' }]}><Input disabled={'accountCount' in value && value.accountCount > 0} /></Form.Item>}
   </Form>
 </Modal>;
}
