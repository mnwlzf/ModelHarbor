import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { App, Alert, Button, Empty, Form, Input, Modal, Select, Space, Switch, Table, Tabs, Tag } from 'antd';
import { ArrowLeftOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Site, type Account, type AccountToken } from '../api';
import ModelPanel from './TokenModels';
import TokenGateway from './TokenGateway';
import AccountManagement from './AccountManagement';
import EditConnection from './EditConnection';
import SiteEditor from './SiteEditor';
import Sub2APIAccountEditor from './Sub2APIAccountEditor';

type CreateKind = 'site' | 'account' | 'key';
type KeyRow = AccountToken & { account: Account };

export default function Sites() {
  const [params, setParams] = useSearchParams();
  const siteId = Number(params.get('siteId'));
  const segment = params.get('segment') === 'keys' ? 'keys' : 'accounts';
  const [search, setSearch] = useState('');
  const [status, setStatus] = useState('all');
  const [accountFilter, setAccountFilter] = useState<number>();
  const [createKind, setCreateKind] = useState<CreateKind | null>(null);
  const [modelKey, setModelKey] = useState<KeyRow | null>(null);
  const [managementAccount, setManagementAccount] = useState<Account | null>(null);
  const [editing, setEditing] = useState<Site | Account | null>(null);
  const [form] = Form.useForm();
  const client = useQueryClient();
  const { message } = App.useApp();
  const sites = useQuery({ queryKey: ['sites'], queryFn: () => api<Site[]>('/sites') });
  const site = sites.data?.find(s => s.id === siteId);
  const accounts = useQuery({ queryKey: ['accounts', siteId], queryFn: () => api<Account[]>(`/sites/${siteId}/accounts`), enabled: !!site });
  const keys = useQuery({
    queryKey: ['site-keys', siteId, accounts.data?.map(a => `${a.id}:${a.enabled}`).join(',')],
    enabled: !!site && !!accounts.data,
    queryFn: async () => (await Promise.all(accounts.data!.map(async account => (await api<AccountToken[]>(`/accounts/${account.id}/tokens`)).map(token => ({ ...token, account }))))).flat(),
  });
  const navigate = (next: URLSearchParams) => { setSearch(''); setStatus('all'); setAccountFilter(undefined); setModelKey(null); setParams(next); };
  const invalidate = () => {
    for (const queryKey of [['sites'], ['accounts'], ['account-tokens'], ['site-keys'], ['key-options'], ['decision']]) client.invalidateQueries({ queryKey });
  };
  const create = useMutation({
    mutationFn: ({ kind, values }: { kind: CreateKind; values: Record<string, unknown> }) => {
      const { accountId, ...body } = values;
      const path = kind === 'site' ? '/sites' : kind === 'account' ? `/sites/${siteId}/accounts` : `/accounts/${accountId}/tokens`;
      return api<{ id: number }>(path, { method: 'POST', body: JSON.stringify(body) });
    },
    onSuccess: ({ id }, { kind }) => {
      invalidate(); setCreateKind(null); form.resetFields();
      if (kind === 'site') navigate(new URLSearchParams({ siteId: String(id) }));
      message.success('已保存');
    },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ path, enabled }: { path: string; enabled: boolean }) => api(path, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: invalidate, onError: e => message.error(e.message),
  });
  const openCreate = (kind: CreateKind) => {
    form.resetFields();
    form.setFieldsValue(kind === 'site' ? { platform: 'sub2api' } : kind === 'key' ? { accountId: accountFilter ?? accounts.data?.[0]?.id, isDefault: false } : {});
    setCreateKind(kind);
  };
  const matches = (name: string, enabled: boolean) => name.toLowerCase().includes(search.toLowerCase()) && (status === 'all' || enabled === (status === 'enabled'));
  const currentModel = modelKey && keys.data?.find(k => k.id === modelKey.id);
  const error = sites.error || (site && (accounts.error || keys.error));
  return <>
    <div className="page-heading">
      <div><div className="eyebrow">UPSTREAM CONNECTIONS</div><Space>{siteId > 0 && <Button icon={<ArrowLeftOutlined />} onClick={() => navigate(new URLSearchParams())}>返回站点</Button>}<h1>{site ? site.name : siteId ? '站点详情' : '站点管理'}</h1>{site && <Tag>{site.platform === 'sub2api' ? 'Sub2API' : 'New API'}</Tag>}</Space><p>{site ? site.baseUrl : '集中浏览站点，进入详情后分类管理账号与调用 Key。'}</p></div>
      <Space><Button icon={<ReloadOutlined />} onClick={invalidate}>刷新列表</Button><Button type="primary" icon={<PlusOutlined />} disabled={!!siteId && !site} onClick={() => openCreate(site ? segment === 'accounts' ? 'account' : 'key' : 'site')}>{site ? segment === 'accounts' ? '添加账号' : '添加 Key' : '添加站点'}</Button></Space>
    </div>
    {error && <Alert type="error" showIcon title={error.message} />}
    {siteId > 0 && !site && !sites.isPending ? <Empty description="站点不存在或已移除" /> : <>
      {site && <Tabs activeKey={segment} onChange={value => navigate(new URLSearchParams({ siteId: String(siteId), segment: value }))} items={[{ key: 'accounts', label: `账号管理 (${accounts.data?.length ?? 0})` }, { key: 'keys', label: `调用 Key 管理 (${keys.data?.length ?? 0})` }]} />}
      <div className="connection-list-toolbar"><Input.Search aria-label="搜索列表" placeholder={site ? segment === 'accounts' ? '搜索账号名称' : '搜索 Key 或账号名称' : '搜索站点名称或地址'} value={search} onChange={e => setSearch(e.target.value)} allowClear style={{ width: 320, maxWidth: '100%' }} />
        <Space wrap><Select aria-label="筛选启停状态" value={status} onChange={setStatus} options={[{ value: 'all', label: '全部状态' }, { value: 'enabled', label: '已启用' }, { value: 'disabled', label: '已停用' }]} />{site && segment === 'keys' && <Select aria-label="筛选账号" placeholder="全部账号" allowClear value={accountFilter} onChange={setAccountFilter} options={accounts.data?.map(a => ({ value: a.id, label: a.name }))} style={{ minWidth: 160 }} />}</Space>
      </div>
      <div className="table-panel">
        {!site ? <Table<Site> rowKey="id" loading={sites.isPending} dataSource={sites.data?.filter(s => matches(s.name + ' ' + s.baseUrl, s.enabled))} scroll={{ x: 760 }} pagination={{ pageSize: 15 }} columns={[
          { title: '站点', render: (_, s) => <div className="site-cell"><span className={'platform-avatar ' + (s.platform === 'sub2api' ? 'purple' : '')}>{s.platform === 'sub2api' ? 'S' : 'N'}</span><div><Button type="link" onClick={() => navigate(new URLSearchParams({ siteId: String(s.id) }))}>{s.name}</Button><div className="muted">{s.baseUrl}</div></div></div> },
          { title: '平台', render: (_, s) => <Tag>{s.platform}</Tag> }, { title: '账号', dataIndex: 'accountCount' }, { title: 'Key', dataIndex: 'keyCount' },
          { title: '状态', render: (_, s) => <Switch checked={s.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/sites/${s.id}`, enabled })} /> },
          { title: '操作', render: (_, s) => <Space><Button type="link" onClick={() => navigate(new URLSearchParams({ siteId: String(s.id), segment: 'accounts' }))}>管理</Button><Button type="link" onClick={() => setEditing(s)}>编辑</Button></Space> },
        ]} /> : segment === 'accounts' ? <Table<Account> rowKey="id" loading={accounts.isPending} dataSource={accounts.data?.filter(a => matches(a.name, a.enabled))} scroll={{ x: 650 }} columns={[
          { title: '账号', dataIndex: 'name' }, { title: '管理凭证', render: (_, a) => <Tag color={a.hasManagementToken ? 'green' : 'default'}>{a.hasManagementToken ? '已加密保存' : '未配置'}</Tag> }, { title: 'Key 数量', dataIndex: 'keyCount' },
          { title: '状态', render: (_, a) => <Switch checked={a.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/accounts/${a.id}`, enabled })} /> },
          { title: '操作', render: (_, a) => <Space><Button type="link" onClick={() => { navigate(new URLSearchParams({ siteId: String(siteId), segment: 'keys' })); setAccountFilter(a.id); }}>查看 Key</Button><Button type="link" onClick={() => setManagementAccount(a)}>同步与设置</Button><Button type="link" onClick={() => setEditing(a)}>编辑</Button></Space> },
        ]} /> : <Table<KeyRow> rowKey="id" loading={keys.isPending} dataSource={keys.data?.filter(k => (!accountFilter || k.account.id === accountFilter) && matches(k.name + ' ' + k.account.name, k.enabled))} scroll={{ x: 700 }} columns={[
          { title: 'Key 名称', render: (_, k) => <Space>{k.name}{k.isDefault && <Tag>默认</Tag>}</Space> }, { title: '所属账号', render: (_, k) => k.account.name },
          { title: '调用密钥', render: (_, k) => <Tag color={k.hasKey ? 'green' : 'orange'}>{k.hasKey ? '已加密保存' : '未配置'}</Tag> },
          { title: '状态', render: (_, k) => <Switch checked={k.enabled} loading={toggle.isPending} checkedChildren="启用" unCheckedChildren="停用" onChange={enabled => toggle.mutate({ path: `/tokens/${k.id}`, enabled })} /> },
          { title: '操作', render: (_, k) => <Button type="link" onClick={() => setModelKey(k)}>模型管理</Button> },
        ]} />}
      </div>
      {site && <Alert className="section-note" type={site.enabled ? 'info' : 'warning'} showIcon title={site.enabled ? '账号和调用 Key 分开管理' : '站点已停用'} description="管理凭证不作为调用 Key 使用。模型禁用名单独立保存在每个 Key 下，停用上级不会改写下级开关。" />}
    </>}
    <Modal title={`${managementAccount?.name ?? ''} · 上游同步与配置`} open={!!managementAccount && !!site} onCancel={() => setManagementAccount(null)} width={1100} footer={null} destroyOnHidden>
      {managementAccount && site && <AccountManagement key={managementAccount.id} account={accounts.data?.find(a=>a.id===managementAccount.id) ?? managementAccount} site={site} />}
    </Modal>
    {editing && !('baseUrl' in editing) && <EditConnection value={editing} onClose={()=>setEditing(null)} onSaved={()=>{invalidate();setEditing(null);}} />}
    {(createKind === 'site' || editing && 'baseUrl' in editing) && <SiteEditor site={editing && 'baseUrl' in editing ? editing : undefined} onClose={()=>{setCreateKind(null);setEditing(null);}} onSaved={id=>{invalidate();setCreateKind(null);setEditing(null);if(!editing)navigate(new URLSearchParams({siteId:String(id)}));}} />}
    <Modal title={`${currentModel?.account.name ?? ''} / ${currentModel?.name ?? ''} · 模型管理`} open={!!modelKey && !!site} onCancel={() => setModelKey(null)} width={1000} footer={null} destroyOnHidden>
      {currentModel && site && <Tabs key={currentModel.id} items={[{ key: 'models', label: '模型目录', children: <ModelPanel token={currentModel} active={site.enabled && currentModel.account.enabled} /> }, { key: 'billing', label: '计费与并发', children: <TokenGateway token={currentModel} /> }]} />}
    </Modal>
    {createKind === 'account' && site?.platform === 'sub2api' && <Sub2APIAccountEditor site={site} onClose={()=>setCreateKind(null)} onSaved={()=>{invalidate();setCreateKind(null);}} />}
    <Modal title={createKind === 'site' ? '添加上游站点' : createKind === 'account' ? '添加账号' : '添加调用 Key'} open={!!createKind && createKind !== 'site' && !(createKind === 'account' && site?.platform === 'sub2api')} onCancel={() => { if (!create.isPending) setCreateKind(null); }} onOk={() => form.submit()} confirmLoading={create.isPending} okText="保存" destroyOnHidden>
      <Form form={form} preserve={false} layout="vertical" onFinish={values => { if (createKind) create.mutate({ kind: createKind, values }); }}>
        <Form.Item name="name" label="名称" rules={[{ required: true, message: '请填写名称' }, { max: 80 }]}><Input autoComplete="off" /></Form.Item>
        {createKind === 'site' && <><Form.Item name="platform" label="平台" rules={[{ required: true }]}><Select options={[{ label: 'Sub2API', value: 'sub2api' }, { label: 'New API', value: 'new-api' }]} /></Form.Item><Form.Item name="baseUrl" label="站点根地址" rules={[{ required: true }, { type: 'url', message: '请输入 HTTP(S) 地址' }]}><Input placeholder="https://api.example.com（不带 /v1）" /></Form.Item></>}
        {createKind === 'account' && <><Form.Item name="accessToken" label="管理 Access Token（可选）"><Input.Password autoComplete="new-password" /></Form.Item><Alert type="info" title="管理凭证仅加密保存，目前不会自动登录或同步 Key。" /></>}
        {createKind === 'key' && <><Form.Item name="accountId" label="所属账号" rules={[{ required: true, message: '请选择账号' }]}><Select options={accounts.data?.map(a => ({ value: a.id, label: a.name }))} /></Form.Item><Form.Item name="apiKey" label="调用 API Key" rules={[{ required: true, message: '请填写密钥' }]}><Input.Password autoComplete="new-password" /></Form.Item><Form.Item name="isDefault" label="设为默认 Key" valuePropName="checked"><Switch /></Form.Item></>}
      </Form>
    </Modal>
  </>;
}
