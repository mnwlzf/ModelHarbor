import { useState } from 'react';
import { App, Alert, Button, Drawer, Empty, Form, Input, Modal, Select, Space, Switch, Table, Tag } from 'antd';
import { ApiOutlined, KeyOutlined, PlusOutlined, ReloadOutlined, TeamOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Site, type Account, type AccountToken } from '../api';

export default function Sites() {
  const [open, setOpen] = useState(false);
  const [selected, setSelected] = useState<Site | null>(null);
  const [form] = Form.useForm();
  const client = useQueryClient();
  const { message } = App.useApp();
  const sites = useQuery({ queryKey: ['sites'], queryFn: () => api<Site[]>('/sites') });
  const create = useMutation({
    mutationFn: (v: unknown) => api('/sites', { method: 'POST', body: JSON.stringify(v) }),
    onSuccess: () => { client.invalidateQueries({ queryKey: ['sites'] }); setOpen(false); form.resetFields(); message.success('站点已保存，接下来添加账号'); },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ id, enabled }: { id: number; enabled: boolean }) => api('/sites/' + id, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: () => { client.invalidateQueries({ queryKey: ['sites'] }); client.invalidateQueries({ queryKey: ['key-options'] }); client.invalidateQueries({ queryKey: ['decision'] }); },
    onError: e => message.error(e.message),
  });
  return <>
    <div className="page-heading">
      <div><div className="eyebrow">UPSTREAM CONNECTIONS</div><h1>站点与账号</h1><p>一个站点，多个账号；每个账号独立管理自己的调用 Key。</p></div>
      <Space><Button icon={<ReloadOutlined />} onClick={() => sites.refetch()}>刷新</Button><Button type="primary" icon={<PlusOutlined />} onClick={() => setOpen(true)}>添加站点</Button></Space>
    </div>
    {sites.error && <Alert type="error" showIcon title={sites.error.message} />}
    <div className="table-panel">
      <Table<Site> rowKey="id" loading={sites.isPending} dataSource={sites.data} scroll={{ x: 850 }}
        locale={{ emptyText: <Empty description="先添加一个上游站点，再配置账号和 Key"><Button type="primary" onClick={() => setOpen(true)}>添加站点</Button></Empty> }}
        columns={[
          { title: '站点', dataIndex: 'name', render: (name: string, site) => <div className="site-cell"><span className={'platform-avatar ' + (site.platform === 'sub2api' ? 'purple' : '')}>{site.platform === 'sub2api' ? 'S' : 'N'}</span><div><strong>{name}</strong><div className="muted">{site.baseUrl}</div></div></div> },
          { title: '平台', dataIndex: 'platform', render: v => <Tag>{v === 'sub2api' ? 'Sub2API' : 'New API'}</Tag> },
          { title: '账号数', dataIndex: 'accountCount' },
          { title: '上游 Key 数', dataIndex: 'keyCount' },
          { title: '站点状态', render: (_, site) => <Switch checked={site.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={toggle.isPending} onChange={enabled => toggle.mutate({ id: site.id, enabled })} /> },
          { title: '操作', render: (_, site) => <Button type="link" icon={<TeamOutlined />} onClick={() => setSelected(site)}>管理账号与 Key</Button> },
        ]} />
    </div>
    <Alert className="section-note" type="info" showIcon title="站点 → 账号 → 上游 Key" description="站点只保存地址和平台。账号管理自己的会话凭证与多个调用 Key；模型读取和路由绑定到具体 Key。停用站点或账号会阻止其所有 Key 参与路由，不会改写 Key 自身的开关。" />
    <Drawer title="添加上游站点" open={open} onClose={() => setOpen(false)} width={480} destroyOnHidden>
      <Form form={form} layout="vertical" initialValues={{ platform: 'sub2api' }} onFinish={v => create.mutate(v)}>
        <Form.Item name="name" label="站点名称" rules={[{ required: true, message: '请填写站点名称' }, { max: 100 }]}><Input placeholder="例如：主力订阅站" /></Form.Item>
        <Form.Item name="platform" label="平台类型" rules={[{ required: true }]}><Select options={[{ label: 'Sub2API', value: 'sub2api' }, { label: 'New API', value: 'new-api' }]} /></Form.Item>
        <Form.Item name="baseUrl" label="站点根地址" rules={[{ required: true }, { type: 'url', message: '请输入 HTTP(S) 地址' }]}><Input placeholder="https://api.example.com（不带 /v1）" /></Form.Item>
        <Alert type="info" title="此处不填写 Key" description="保存站点后进入“管理账号与 Key”，为各账号分别添加调用密钥。" />
        <Button type="primary" block htmlType="submit" loading={create.isPending} style={{ marginTop: 20 }}>保存站点</Button>
      </Form>
    </Drawer>
    <Drawer title={selected ? selected.name + ' · 账号与 Key' : '账号管理'} width={860} open={!!selected} onClose={() => setSelected(null)} destroyOnHidden>
      {selected && <AccountPanel site={selected} />}
    </Drawer>
  </>;
}

function AccountPanel({ site }: { site: Site }) {
  const [open, setOpen] = useState(false);
  const [selected, setSelected] = useState<Account | null>(null);
  const [form] = Form.useForm();
  const { message } = App.useApp();
  const client = useQueryClient();
  const accounts = useQuery({ queryKey: ['accounts', site.id], queryFn: () => api<Account[]>('/sites/' + site.id + '/accounts') });
  const refresh = () => {
    client.invalidateQueries({ queryKey: ['accounts', site.id] });
    client.invalidateQueries({ queryKey: ['sites'] });
    client.invalidateQueries({ queryKey: ['key-options'] });
    client.invalidateQueries({ queryKey: ['decision'] });
  };
  const create = useMutation({
    mutationFn: (v: unknown) => api('/sites/' + site.id + '/accounts', { method: 'POST', body: JSON.stringify(v) }),
    onSuccess: () => { refresh(); setOpen(false); form.resetFields(); message.success('账号已添加'); },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ id, enabled }: { id: number; enabled: boolean }) => api('/accounts/' + id, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: refresh, onError: e => message.error(e.message),
  });
  return <>
    <Alert type={site.enabled ? 'info' : 'warning'} showIcon title={site.enabled ? '账号彼此独立，Key 归属明确' : '该站点已停用，以下账号的 Key 暂不参与路由'} description="管理凭证用于后续日志与账号能力接入；模型调用必须选择账号下的上游 Key。管理凭证与调用 Key 不混用。" />
    <div className="hierarchy-toolbar"><strong><TeamOutlined /> 账号列表</strong><Button type="primary" icon={<PlusOutlined />} onClick={() => setOpen(true)}>添加账号</Button></div>
    {accounts.error && <Alert type="error" title={accounts.error.message} />}
    <Table<Account> rowKey="id" dataSource={accounts.data} loading={accounts.isPending} pagination={false} scroll={{ x: 600 }}
      locale={{ emptyText: '此站点还没有账号' }}
      columns={[
        { title: '账号', dataIndex: 'name' },
        { title: '管理凭证', render: (_, a) => <Tag color={a.hasManagementToken ? 'green' : 'default'}>{a.hasManagementToken ? '已加密保存' : '未配置'}</Tag> },
        { title: 'Key 数量', dataIndex: 'keyCount' },
        { title: '账号状态', render: (_, a) => <Switch checked={a.enabled} loading={toggle.isPending} onChange={enabled => toggle.mutate({ id: a.id, enabled })} /> },
        { title: '操作', render: (_, a) => <Button type="link" icon={<KeyOutlined />} onClick={() => setSelected(a)}>管理 Key</Button> },
      ]} />
    <Modal title="添加账号" open={open} onCancel={() => setOpen(false)} onOk={() => form.submit()} confirmLoading={create.isPending} okText="添加账号">
      <Form form={form} layout="vertical" onFinish={v => create.mutate(v)}>
        <Form.Item label="账号名称" name="name" rules={[{ required: true, message: '请填写账号名称' }, { max: 80 }]}><Input placeholder="例如：个人账号 / 工作账号" /></Form.Item>
        <Form.Item label="管理 Access Token（可选）" name="accessToken"><Input.Password autoComplete="new-password" placeholder="不填写也可手动管理调用 Key" /></Form.Item>
        <Alert type="info" title="管理凭证目前仅加密保存" description="尚未接入上游自动登录、会话刷新或日志采集接口；填写管理凭证不会自动获取 Key。" />
      </Form>
    </Modal>
    <Drawer title={selected ? selected.name + ' · 上游 Key' : '上游 Key'} width={720} open={!!selected} onClose={() => setSelected(null)} destroyOnHidden>
      {selected && <KeyPanel account={accounts.data?.find(a => a.id === selected.id) ?? selected} site={site} />}
    </Drawer>
  </>;
}

function KeyPanel({ account, site }: { account: Account; site: Site }) {
  const [open, setOpen] = useState(false);
  const [testing, setTesting] = useState<number | null>(null);
  const [models, setModels] = useState<{ name: string; items: string[] } | null>(null);
  const [form] = Form.useForm();
  const { message } = App.useApp();
  const client = useQueryClient();
  const keys = useQuery({ queryKey: ['account-tokens', account.id], queryFn: () => api<AccountToken[]>('/accounts/' + account.id + '/tokens') });
  const refresh = () => {
    client.invalidateQueries({ queryKey: ['account-tokens', account.id] });
    client.invalidateQueries({ queryKey: ['accounts', site.id] });
    client.invalidateQueries({ queryKey: ['sites'] });
    client.invalidateQueries({ queryKey: ['key-options'] });
    client.invalidateQueries({ queryKey: ['decision'] });
  };
  const create = useMutation({
    mutationFn: (v: unknown) => api('/accounts/' + account.id + '/tokens', { method: 'POST', body: JSON.stringify(v) }),
    onSuccess: () => { refresh(); setOpen(false); form.resetFields(); message.success('上游 Key 已加密保存'); },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ id, enabled }: { id: number; enabled: boolean }) => api('/tokens/' + id, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: refresh, onError: e => message.error(e.message),
  });
  const discover = async (key: AccountToken) => {
    setTesting(key.id);
    try { const result = await api<{ models: string[] }>('/tokens/' + key.id + '/models', { method: 'POST' }); setModels({ name: key.name, items: result.models }); }
    catch (e) { message.error((e as Error).message); }
    finally { setTesting(null); }
  };
  return <>
    <Alert type={site.enabled && account.enabled ? 'info' : 'warning'} showIcon
      title={site.name + ' / ' + account.name}
      description={site.enabled && account.enabled ? '不同 Key 可能拥有不同模型权限。模型读取和路由将使用所选 Key。' : '上级站点或账号已停用；Key 的独立开关保留，重新启用上级后恢复原设置。'} />
    <div className="hierarchy-toolbar"><strong><KeyOutlined /> 调用 Key 列表</strong><Button type="primary" icon={<PlusOutlined />} onClick={() => setOpen(true)}>添加 Key</Button></div>
    {keys.error && <Alert type="error" title={keys.error.message} />}
    <Table<AccountToken> rowKey="id" dataSource={keys.data} loading={keys.isPending} pagination={false} scroll={{ x: 540 }}
      locale={{ emptyText: '此账号还没有调用 Key' }}
      columns={[
        { title: 'Key 名称', render: (_, key) => <Space>{key.name}{key.isDefault && <Tag>默认</Tag>}</Space> },
        { title: '调用密钥', render: (_, key) => <Tag color={key.hasKey ? 'green' : 'orange'}>{key.hasKey ? '已加密保存' : '需补充'}</Tag> },
        { title: 'Key 状态', render: (_, key) => <Switch checked={key.enabled} loading={toggle.isPending} onChange={enabled => toggle.mutate({ id: key.id, enabled })} /> },
        { title: '操作', render: (_, key) => <Button type="link" icon={<ApiOutlined />} disabled={!site.enabled || !account.enabled || !key.enabled || !key.hasKey} loading={testing === key.id} onClick={() => discover(key)}>读取模型</Button> },
      ]} />
    <Modal title="添加上游 Key" open={open} onCancel={() => setOpen(false)} onOk={() => form.submit()} confirmLoading={create.isPending} okText="保存 Key">
      <Form form={form} layout="vertical" initialValues={{ isDefault: !keys.data?.length }} onFinish={v => create.mutate(v)}>
        <Form.Item label="Key 名称" name="name" rules={[{ required: true, message: '请填写 Key 名称' }, { max: 80 }]}><Input placeholder="例如：高倍率组 / 备用 Key" /></Form.Item>
        <Form.Item label="调用 API Key" name="apiKey" rules={[{ required: true, message: '请填写密钥' }]}><Input.Password autoComplete="new-password" placeholder="此账号签发的调用密钥" /></Form.Item>
        <Form.Item label="设为默认 Key" name="isDefault" valuePropName="checked"><Switch /></Form.Item>
        <Alert type="info" title="保存后不回显完整密钥" description="默认 Key 只是账号内的默认标记。路由仍明确绑定选定的 Key，切换默认不会改写现有路由。" />
      </Form>
    </Modal>
    <Modal title={(models?.name ?? '') + ' · 模型目录'} open={!!models} onCancel={() => setModels(null)} footer={<Button onClick={() => setModels(null)}>关闭</Button>}>
      <div className="model-tags">{models?.items.length ? models.items.map(m => <Tag key={m}>{m}</Tag>) : <Empty description="该 Key 未返回可用模型" />}</div>
    </Modal>
  </>;
}
