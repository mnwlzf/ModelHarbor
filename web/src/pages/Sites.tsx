import { useState } from 'react';
import { App, Alert, Button, Empty, Form, Input, Modal, Select, Space, Switch, Table, Tabs, Tag } from 'antd';
import { ApiOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Site, type Account, type AccountToken } from '../api';
import ModelPanel from './TokenModels';
import TokenGateway from './TokenGateway';

type CreateKind = 'site' | 'account' | 'key';

export default function Sites() {
  const [siteId, setSiteId] = useState<number>();
  const sites = useQuery({ queryKey: ['sites'], queryFn: () => api<Site[]>('/sites') });
  const site = sites.data?.find(s => s.id === siteId) ?? sites.data?.[0];
  return <>
    <div className="page-heading">
      <div><div className="eyebrow">UPSTREAM WORKSPACE</div><h1>站点与账号</h1><p>切换站点和账号，直接管理 Key、模型、计费与并发。</p></div>
      <Button icon={<ReloadOutlined />} loading={sites.isFetching} onClick={() => sites.refetch()}>刷新站点</Button>
    </div>
    {sites.error && <Alert type="error" showIcon title={sites.error.message} />}
    <UpstreamWorkspace key={site?.id ?? 'empty'} sites={sites.data ?? []} site={site} loading={sites.isPending} onSiteChange={setSiteId} />
  </>;
}

function UpstreamWorkspace({ sites, site, loading, onSiteChange }: { sites: Site[]; site?: Site; loading: boolean; onSiteChange: (id: number) => void }) {
  const [accountId, setAccountId] = useState<number>();
  const [tokenId, setTokenId] = useState<number>();
  const [createKind, setCreateKind] = useState<CreateKind | null>(null);
  const [form] = Form.useForm();
  const client = useQueryClient();
  const { message } = App.useApp();
  const accounts = useQuery({ queryKey: ['accounts', site?.id], queryFn: () => api<Account[]>(`/sites/${site!.id}/accounts`), enabled: !!site });
  const account = accounts.data?.find(a => a.id === accountId) ?? accounts.data?.[0];
  const keys = useQuery({ queryKey: ['account-tokens', account?.id], queryFn: () => api<AccountToken[]>(`/accounts/${account!.id}/tokens`), enabled: !!account });
  const token = keys.data?.find(k => k.id === tokenId) ?? keys.data?.[0];
  const invalidate = () => {
    for (const queryKey of [['sites'], ['accounts'], ['account-tokens'], ['key-options'], ['decision']]) client.invalidateQueries({ queryKey });
  };
  const create = useMutation({
    mutationFn: ({ kind, values }: { kind: CreateKind; values: unknown }) => {
      const path = kind === 'site' ? '/sites' : kind === 'account' ? `/sites/${site!.id}/accounts` : `/accounts/${account!.id}/tokens`;
      return api<{ id: number }>(path, { method: 'POST', body: JSON.stringify(values) });
    },
    onSuccess: ({ id }, { kind }) => {
      invalidate(); setCreateKind(null); form.resetFields();
      if (kind === 'site') onSiteChange(id);
      if (kind === 'account') { setAccountId(id); setTokenId(undefined); }
      if (kind === 'key') setTokenId(id);
      message.success(kind === 'site' ? '站点已添加' : kind === 'account' ? '账号已添加' : 'Key 已加密保存');
    },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ path, enabled }: { path: string; enabled: boolean }) => api(path, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: invalidate, onError: e => message.error(e.message),
  });
  const openCreate = (kind: CreateKind) => {
    form.resetFields();
    form.setFieldsValue(kind === 'site' ? { platform: 'sub2api' } : kind === 'key' ? { isDefault: !keys.data?.length } : {});
    setCreateKind(kind);
  };
  return <>
    <section className="upstream-context">
      <div className="upstream-context-item"><label htmlFor="site-picker">站点</label>
        <Space.Compact block><Select id="site-picker" aria-label="选择站点" showSearch optionFilterProp="label" value={site?.id} loading={loading} placeholder="选择站点" onChange={onSiteChange} options={sites.map(s => ({ value: s.id, label: `${s.name}${s.enabled ? '' : ' · 已停用'}` }))} /><Button icon={<PlusOutlined />} onClick={() => openCreate('site')}>添加站点</Button></Space.Compact>
        {site && <div className="context-meta"><span className="muted">{site.platform === 'sub2api' ? 'Sub2API' : 'New API'} · {site.baseUrl}</span><Switch aria-label="站点状态" size="small" checked={site.enabled} loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/sites/${site.id}`, enabled })} /></div>}
      </div>
      <div className="upstream-context-item"><label htmlFor="account-picker">账号</label>
        <Space.Compact block><Select id="account-picker" aria-label="选择账号" showSearch optionFilterProp="label" value={account?.id} disabled={!site} loading={!!site && accounts.isPending} placeholder="选择账号" onChange={id => { setAccountId(id); setTokenId(undefined); }} options={accounts.data?.map(a => ({ value: a.id, label: `${a.name}${a.enabled ? '' : ' · 已停用'}` }))} /><Button icon={<PlusOutlined />} disabled={!site} onClick={() => openCreate('account')}>添加账号</Button></Space.Compact>
        {account && <div className="context-meta"><span className="muted">管理凭证{account.hasManagementToken ? '已加密保存' : '未配置'} · {account.keyCount} 个 Key</span><Switch aria-label="账号状态" size="small" checked={account.enabled} loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/accounts/${account.id}`, enabled })} /></div>}
      </div>
    </section>
    {accounts.error && <Alert type="error" showIcon title={accounts.error.message} />}
    {(site && !site.enabled || account && !account.enabled) && <Alert className="section-note" type="warning" showIcon title="上级站点或账号已停用：仍可维护模型策略，但不能刷新上游目录，Key 也不参与路由。" />}
    <div className="upstream-flat-workspace">
      <section className="upstream-key-rail">
        <div className="workspace-section-heading"><strong>调用 Key</strong><Button size="small" icon={<PlusOutlined />} disabled={!account} onClick={() => openCreate('key')}>添加 Key</Button></div>
        {keys.error && <Alert type="error" title={keys.error.message} />}
        <Table<AccountToken> rowKey="id" size="small" loading={!!account && keys.isPending} dataSource={account ? keys.data : []} pagination={false}
          rowClassName={k => k.id === token?.id ? 'selected-key-row' : ''}
          locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={!site ? '先添加站点' : !account ? '先添加账号' : '添加 Key 后直接管理模型'} /> }}
          columns={[
            { title: 'Key', render: (_, k) => <Button type="link" className="key-select-button" onClick={() => setTokenId(k.id)}><span>{k.name}{k.isDefault && <Tag>默认</Tag>}<small>{k.hasKey ? '密钥已加密保存' : '未配置密钥'}</small></span></Button> },
            { title: '状态', width: 62, render: (_, k) => <Switch aria-label={`${k.name} Key 状态`} size="small" checked={k.enabled} loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/tokens/${k.id}`, enabled })} /> },
          ]} />
      </section>
      <section className="upstream-model-content">
        {token && account && site ? <>
          <div className="workspace-section-heading"><div><strong><ApiOutlined /> {token.name} · Key 管理</strong><p className="muted">{site.name} / {account.name} / {token.name}</p></div><Tag color={site.enabled && account.enabled && token.enabled ? 'green' : 'default'}>{site.enabled && account.enabled && token.enabled ? '已启用' : '已停用'}</Tag></div>
          <Tabs key={token.id} items={[{ key: "models", label: "模型目录", children: <ModelPanel token={token} active={site.enabled && account.enabled} /> }, { key: "billing", label: "计费与并发", children: <TokenGateway token={token} /> }]} />
        </> : <Empty description="添加或选择 Key 后，在这里管理模型、计费与并发" />}
      </section>
    </div>
    <Modal title={createKind === 'site' ? '添加上游站点' : createKind === 'account' ? '添加账号' : '添加调用 Key'} open={!!createKind} onCancel={() => { if (!create.isPending) setCreateKind(null); }} onOk={() => form.submit()} confirmLoading={create.isPending} okText="保存" destroyOnHidden>
      <Form form={form} preserve={false} layout="vertical" onFinish={values => { if (createKind) create.mutate({ kind: createKind, values }); }}>
        <Form.Item name="name" label={createKind === 'site' ? '站点名称' : createKind === 'account' ? '账号名称' : 'Key 名称'} rules={[{ required: true, message: '请填写名称' }, { max: 80 }]}><Input autoComplete="off" /></Form.Item>
        {createKind === 'site' && <>
          <Form.Item name="platform" label="平台" rules={[{ required: true }]}><Select options={[{ label: 'Sub2API', value: 'sub2api' }, { label: 'New API', value: 'new-api' }]} /></Form.Item>
          <Form.Item name="baseUrl" label="站点根地址" rules={[{ required: true }, { type: 'url', message: '请输入 HTTP(S) 地址' }]}><Input placeholder="https://api.example.com（不带 /v1）" /></Form.Item>
        </>}
        {createKind === 'account' && <><Form.Item name="accessToken" label="管理 Access Token（可选）"><Input.Password autoComplete="new-password" /></Form.Item><Alert type="info" title="管理凭证与调用 Key 分开保存，不会自动登录或同步 Key。" /></>}
        {createKind === 'key' && <>
          <Form.Item name="apiKey" label="调用 API Key" rules={[{ required: true, message: '请填写密钥' }]}><Input.Password autoComplete="new-password" /></Form.Item>
          <Form.Item name="isDefault" label="设为默认 Key" valuePropName="checked"><Switch /></Form.Item>
          <Alert type="info" title="密钥加密保存且不回显；默认标记不会改写现有路由。" />
        </>}
      </Form>
    </Modal>
  </>;
}
