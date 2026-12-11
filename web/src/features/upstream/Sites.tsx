import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { App, Alert, Button, Card, Empty, Form, Input, Modal, Popconfirm, Select, Space, Switch, Table, type TableColumnsType, Tabs, Tag, Tooltip, Typography } from 'antd';
import { ArrowLeftOutlined, CopyOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, syncErrorText, type Site, type Account, type AccountToken } from '../../api';
import { formatTime } from '../../time';
import { logRateFresh } from '../../log-view';
import { refreshEvery } from '../../refresh';
import ModelPanel from './TokenModels';
import ModelPool from './ModelPool';
import TokenGateway from './TokenGateway';
import AccountManagement from './AccountManagement';
import EditConnection from './EditConnection';
import SiteEditor from './SiteEditor';
import Sub2APIAccountEditor from './Sub2APIAccountEditor';
import KeyEditor from './KeyEditor';
import KeyGroupCreator from './KeyGroupCreator';

type CreateKind = 'site' | 'account' | 'key';
type KeyRow = AccountToken & { account: Account };

// Upstream facts come from the last management snapshot. An empty status means
// "not synced yet", which must not read as healthy.
const upstreamStates: Record<string, { label: string; color?: string }> = { active: { label: '启用', color: 'green' }, inactive: { label: '未激活', color: 'red' }, disabled: { label: '停用', color: 'red' }, expired: { label: '已到期', color: 'red' }, exhausted: { label: '额度耗尽', color: 'orange' } };
const upstreamState = (value: string) => upstreamStates[value] || (value ? { label: value } : { label: '未同步' });
// Sub2API treats quota 0 as "unlimited", so it must never read as a spent $0.00
// budget; only a synced key can report it, an unsynced one stays unknown.
const quotaText = (key: AccountToken) => {
 if (key.quota == null || key.quota === 0) return key.upstreamSyncedAt ? '不限' : '—';
 return `$${(key.quotaUsed ?? 0).toFixed(2)} / $${key.quota.toFixed(2)}`;
};
const expiryText = (key: AccountToken) => key.upstreamExpiresAt ? formatTime(key.upstreamExpiresAt) : key.upstreamSyncedAt ? '长期有效' : '—';
// 日志倍率：上游用量日志里最近一笔匹配成功的那一行实际按什么倍率计费。倍率窗口就是按
// 它（24 小时内）判定的，所以这里必须同时给出「什么时候获取到的」，不能只给一个数字。
const logRateText = (key: AccountToken) => key.logRate == null ? '—' : `×${key.logRate}`;
const logRateTip = (key: AccountToken) => {
  if (key.logRate == null) return '还没有匹配到带倍率的上游用量日志；倍率窗口此时按快照倍率判断';
  const fresh = logRateFresh(key.logRateAt);
  return [
    `上游调用于 ${formatTime(key.logRateAt)}，对账匹配于 ${formatTime(key.logRateMatchedAt)}`,
    `快照倍率 ×${key.snapshotRate ?? '未知'}`,
    key.rateDrift ? '与快照倍率不一致：已触发账号数据更新，倍率窗口按日志倍率判断' : '与快照倍率一致',
    fresh ? '24 小时内，倍率窗口按日志倍率判断' : '已超过 24 小时，倍率窗口退回快照倍率',
  ].join('；');
};

export default function Sites() {
  const [params, setParams] = useSearchParams();
  const siteId = Number(params.get('siteId'));
  const segment = params.get('segment') === 'keys' ? 'keys' : 'accounts';
  const [search, setSearch] = useState('');
  const [status, setStatus] = useState('all');
  const [accountFilter, setAccountFilter] = useState<number>();
  const [createKind, setCreateKind] = useState<CreateKind | null>(null);
  const [modelKey, setModelKey] = useState<KeyRow | null>(null);
	const [keyTab,setKeyTab]=useState('models');
	const [poolDirty,setPoolDirty]=useState(false);
  const [managementAccount, setManagementAccount] = useState<Account | null>(null);
  const [editing, setEditing] = useState<Site | Account | null>(null);
  const [keyEditing, setKeyEditing] = useState<KeyRow | null>(null);
  const [groupCreatorFor, setGroupCreatorFor] = useState<Account | null>(null);
  // 调用 Key 管理默认每 5 秒刷新一次：日志倍率来自对账（每 10 秒一拍），操作员要能看着
  // 这一列跟上最新一次匹配，而不是手动刷新。
  const [autoRefresh, setAutoRefresh] = useState(true);
  const [form] = Form.useForm();
  const client = useQueryClient();
  const { message } = App.useApp();
  const sites = useQuery({ queryKey: ['sites'], queryFn: () => api<Site[]>('/sites') });
  const site = sites.data?.find(s => s.id === siteId);
  const accounts = useQuery({ queryKey: ['accounts', siteId], queryFn: () => api<Account[]>(`/sites/${siteId}/accounts`), enabled: !!site });
  const keys = useQuery({
    queryKey: ['site-keys', siteId, accounts.data?.map(a => `${a.id}:${a.enabled}`).join(',')],
    enabled: !!site && !!accounts.data,
    refetchInterval: autoRefresh ? refreshEvery.keys : false,
    queryFn: async () => (await Promise.all(accounts.data!.map(async account => (await api<AccountToken[]>(`/accounts/${account.id}/tokens`)).map(token => ({ ...token, account }))))).flat(),
  });
  const navigate = (next: URLSearchParams) => { setSearch(''); setStatus('all'); setAccountFilter(undefined); setModelKey(null); setParams(next); };
  const invalidate = () => {
    // A sync changes identity, keys and billing evidence, so every view derived
    // from them must refetch: leaving model-pools/routes/token-gateway cached made
    // the pool and routing pages keep showing the pre-sync state.
    for (const queryKey of [['sites'], ['accounts'], ['account-tokens'], ['site-keys'], ['key-options'], ['decision'], ['model-pools'], ['routes'], ['token-gateway']]) client.invalidateQueries({ queryKey });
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
  // One click refreshes every account of this site and re-confirms the billing of
  // keys whose evidence expired; without it the operator had to visit each account
  // and each key separately.
  const syncSite = useMutation({
    mutationFn: (id: number) => api<{ accounts: number; synced: number; failed: number; results: { name: string; ok: boolean; error?: string; billingConfirmed: number; billingFailed?: number }[] }>(`/sites/${id}/sync`, { method: 'POST' }),
    onSuccess: data => {
      invalidate();
      const keys = data.results.reduce((sum, item) => sum + (item.billingConfirmed || 0), 0);
      // "Confirmed" and "not confirmed" are different outcomes: a subscription or
      // unverified key cannot be priced, so the sync must not report it as done.
      const skipped = data.results.reduce((sum, item) => sum + (item.billingFailed || 0), 0);
      const billing = `核验计费 ${keys} 个 Key${skipped ? `，${skipped} 个无法核验（订阅/未核验/无上游 ID）` : ''}`;
      const failed = data.results.filter(item => !item.ok);
      if (failed.length) message.warning(`同步完成：成功 ${data.synced} / 失败 ${failed.length}；${billing}。失败账号：${failed.map(item => item.name + '(' + syncErrorText(item.error) + ')').join('、')}`);
      else message.success(`同步完成：${data.synced} 个账号，${billing}`);
    },
    onError: e => message.error(e.message),
  });
  const removeAccount = useMutation({    mutationFn: (id:number) => api<{deleted:{accounts:number;keys:number;channels:number;routesRetired:number}}>(`/accounts/${id}`, {method:'DELETE'}),
    onSuccess: data => { invalidate(); setManagementAccount(null); setEditing(null); const d=data?.deleted; message.success(d?`账号已删除，移除 ${d.keys} 个 Key、${d.channels} 个路由候选${d.routesRetired?`，停用 ${d.routesRetired} 条空路由`:''}`:'账号已删除'); },
    onError: e => message.error(e.message),
  });
  const removeSite = useMutation({
    mutationFn: (id:number) => api<{deleted:{accounts:number;keys:number;channels:number;routesRetired:number}}>(`/sites/${id}`, {method:'DELETE'}),
    onSuccess: (data, id) => { invalidate(); const d=data?.deleted; message.success(d?`站点已删除：${d.accounts} 个账号、${d.keys} 个 Key、${d.channels} 个候选${d.routesRetired?`，停用 ${d.routesRetired} 条空路由`:''}`:'站点已删除'); if(siteId===id) navigate(new URLSearchParams()); },
    onError: e => message.error(e.message),
  });
  const toggle = useMutation({
    mutationFn: ({ path, enabled }: { path: string; enabled: boolean }) => api<{ upstreamSynced?: boolean; message?: string }>(path, { method: 'PATCH', body: JSON.stringify({ enabled }) }),
    onSuccess: data => { invalidate(); if (data?.message) message.info(data.message); },
    onError: e => message.error(e.message),
  });
  const removeKey = useMutation({
    mutationFn: (id: number) => api<{ upstreamSynced: boolean; message: string }>(`/tokens/${id}`, { method: 'DELETE' }),
    onSuccess: data => { invalidate(); message.success(data.message); },
    onError: e => message.error(e.message),
  });
  const openCreate = (kind: CreateKind) => {
    form.resetFields();
    form.setFieldsValue(kind === 'site' ? { platform: 'sub2api' } : kind === 'key' ? { accountId: accountFilter ?? accounts.data?.[0]?.id, isDefault: false } : {});
    setCreateKind(kind);
  };
  const matches = (name: string, enabled: boolean) => name.toLowerCase().includes(search.toLowerCase()) && (status === 'all' || enabled === (status === 'enabled'));
  const currentModel = modelKey && keys.data?.find(k => k.id === modelKey.id);
  const requestedModelID=Number(params.get('modelKey'));
	useEffect(()=>{if(requestedModelID>0&&keys.data&&!modelKey){const requested=keys.data.find(k=>k.id===requestedModelID);if(requested){setModelKey(requested);setKeyTab(params.get('keyTab')==='pool'?'pool':'models');}}},[requestedModelID,keys.data,modelKey,params]);
	const openKey=(key:KeyRow,tab:string)=>{setPoolDirty(false);setKeyTab(tab);setModelKey(key)};
	const closeKey=()=>{const close=()=>{setPoolDirty(false);setModelKey(null);if(params.has('modelKey')){const next=new URLSearchParams(params);next.delete('modelKey');next.delete('keyTab');setParams(next,{replace:true});}};if(poolDirty)Modal.confirm({title:'放弃此 Key 未保存的探测配置？',onOk:close});else close()};
	const changeKeyTab=(tab:string)=>{if(poolDirty)Modal.confirm({title:'放弃此 Key 未保存的探测配置？',onOk:()=>{setPoolDirty(false);setKeyTab(tab)}});else setKeyTab(tab)};
  // 完整密钥不进列表：点击时按需读取一次并直接写入剪贴板；剪贴板不可用时改为弹窗展示。
  const [revealed, setRevealed] = useState('');
  const copySecret = useMutation({
    mutationFn: async (id: number) => (await api<{ secret: string }>(`/tokens/${id}/secret`)).secret,
    onSuccess: async secret => {
      try { await navigator.clipboard.writeText(secret); message.success('完整密钥已复制到剪贴板'); }
      catch { setRevealed(secret); }
    },
    onError: e => message.error(e.message),
  });
  const error = sites.error || (site && (accounts.error || keys.error));
  // 调用 Key 按账号分组：一个站点下可能有多个账号，每个账号下又有多个 Key。
  // 站点是当前页面固定的上级，不再逐行重复；账号作为分组标题，只出现一次。
  const [collapsed, setCollapsed] = useState<Record<number, boolean>>({});
  const keyFilterActive = !!search || status !== 'all' || !!accountFilter;
  const visibleKeys = (keys.data ?? []).filter(k => (!accountFilter || k.account.id === accountFilter) && matches(k.name + ' ' + k.account.name, k.enabled));
  const keyGroups = (accounts.data ?? []).map(account => ({ account, keys: visibleKeys.filter(k => k.account.id === account.id) })).filter(group => group.keys.length > 0 || !keyFilterActive);
  const keyColumns: TableColumnsType<KeyRow> = [
    { title: '令牌名称', width: 140, render: (_, k) => <span className="key-name"><span className="key-name-text">{k.name}</span>{k.isDefault && <Tag>默认</Tag>}</span> },
    { title: '密钥', width: 130, render: (_, k) => k.hasKey
      ? <Tooltip title="点击复制完整密钥"><button type="button" className="key-secret" disabled={copySecret.isPending && copySecret.variables === k.id} onClick={() => copySecret.mutate(k.id)}><CopyOutlined />{copySecret.isPending && copySecret.variables === k.id ? '复制中…' : k.secretHint || '已配置'}</button></Tooltip>
      : <span className="muted">未配置</span> },
    { title: '分组', width: 270, render: (_, k) => k.groupName ? <span className="key-group"><span className="key-group-name" title={k.groupName}>{k.groupName}</span>{k.groupPlatform && <span className="key-group-platform">{k.groupPlatform}</span>}{k.groupRate !== null && <span className="key-group-rate">×{k.groupRate}</span>}</span> : <span className="muted">未同步</span> },
    { title: '日志倍率', width: 190, render: (_, k) => <Tooltip title={logRateTip(k)}><div>
        <div>{logRateText(k)}{k.rateDrift && <Tag color="warning" style={{ marginLeft: 6 }}>倍率与日志不符</Tag>}{k.logRate != null && !logRateFresh(k.logRateAt) && <Tag style={{ marginLeft: 6 }}>已过期</Tag>}</div>
        {k.logRate != null && <div className="muted">获取于 {formatTime(k.logRateMatchedAt)}</div>}
      </div></Tooltip> },
    { title: '上游状态', width: 92, render: (_, k) => { const state = upstreamState(k.upstreamStatus); return <Tooltip title={k.upstreamSyncedAt ? `上游快照同步于 ${formatTime(k.upstreamSyncedAt)}` : '尚未同步上游账号，状态未知'}><Tag color={state.color}>{state.label}</Tag></Tooltip>; } },
    { title: '有效期', width: 110, render: (_, k) => <span className="muted">{expiryText(k)}</span> },
    { title: '额度', width: 100, render: (_, k) => <Tooltip title={k.quota === 0 ? '上游额度 0 表示不限，不是已用完' : k.quota == null ? '尚未同步上游额度' : '已用 / 总额度'}><span className={k.quota == null ? 'muted' : undefined}>{quotaText(k)}</span></Tooltip> },
    { title: '状态', width: 80, render: (_, k) => <Tooltip title="仅在本系统启用或禁用该 Key 参与调度；不会修改上游站点中的 Key 状态"><Switch checked={k.enabled} loading={toggle.isPending} checkedChildren="启用" unCheckedChildren="禁用" onChange={enabled => toggle.mutate({ path: `/tokens/${k.id}`, enabled })} /></Tooltip> },
    { title: '操作', key: 'ops', fixed: 'right', width: 190, className: 'table-action-cell', render: (_, k) => <Space size={10} wrap={false}><Button type="link" onClick={() => openKey(k,'models')}>模型</Button><Button type="link" onClick={() => openKey(k,'pool')}>维护 / 探测</Button><Button type="link" onClick={() => setKeyEditing(k)}>编辑</Button><Popconfirm title="删除此调用 Key？" description="会先删除上游站点中的该 Key（按站点平台执行），再删除本地记录；仍被路由引用时不允许删除。" okText="删除" cancelText="取消" onConfirm={() => removeKey.mutate(k.id)}><Button type="link" danger disabled={removeKey.isPending}>删除</Button></Popconfirm></Space> },
  ];
  return <>
    <div className="page-heading">
      <div><div className="eyebrow">UPSTREAM CONNECTIONS</div><Space>{siteId > 0 && <Button icon={<ArrowLeftOutlined />} onClick={() => navigate(new URLSearchParams())}>返回站点</Button>}<h1>{site ? site.name : siteId ? '站点详情' : '站点管理'}</h1>{site && <Tag>{site.platform === 'sub2api' ? 'Sub2API' : 'New API'}</Tag>}</Space><p>{site ? site.baseUrl : '集中浏览站点，进入详情后分类管理账号与调用 Key。'}</p></div>
      <Space><Button icon={<ReloadOutlined />} onClick={invalidate}>刷新列表</Button>{site && site.platform === 'sub2api' && <Tooltip title={site.enabled ? '同步该站点全部账号：刷新身份/余额/分组/Key，并为缺少有效计费证据的 Key 重新核验' : '站点已停用，启用后才能同步'}><Button loading={syncSite.isPending} disabled={!site.enabled} onClick={() => syncSite.mutate(site.id)}>同步全部账号</Button></Tooltip>}{site && segment === 'keys' && site.platform === 'sub2api' && <Button disabled={!accounts.data?.length} onClick={() => setGroupCreatorFor(accounts.data?.find(a => a.id === accountFilter) ?? accounts.data?.[0] ?? null)}>按分组创建</Button>}<Button type="primary" icon={<PlusOutlined />} disabled={!!siteId && !site} onClick={() => openCreate(site ? segment === 'accounts' ? 'account' : 'key' : 'site')}>{site ? segment === 'accounts' ? '添加账号' : '添加 Key' : '添加站点'}</Button></Space>
    </div>
    {error && <Alert type="error" showIcon title={error.message} />}
    {siteId > 0 && !site && !sites.isPending ? <Empty description="站点不存在或已移除" /> : <>
      {site && <Tabs activeKey={segment} onChange={value => navigate(new URLSearchParams({ siteId: String(siteId), segment: value }))} items={[{ key: 'accounts', label: `账号管理 (${accounts.data?.length ?? 0})` }, { key: 'keys', label: `调用 Key 管理 (${keys.data?.length ?? 0})` }]} />}
      <div className="connection-list-toolbar"><Input.Search aria-label="搜索列表" placeholder={site ? segment === 'accounts' ? '搜索账号名称' : '搜索 Key 或账号名称' : '搜索站点名称或地址'} value={search} onChange={e => setSearch(e.target.value)} allowClear style={{ width: 320, maxWidth: '100%' }} />
        <Space wrap><Select aria-label="筛选启停状态" value={status} onChange={setStatus} options={[{ value: 'all', label: '全部状态' }, { value: 'enabled', label: '已启用' }, { value: 'disabled', label: '已停用' }]} />{site && segment === 'keys' && <Select aria-label="筛选账号" placeholder="全部账号" allowClear value={accountFilter} onChange={setAccountFilter} options={accounts.data?.map(a => ({ value: a.id, label: a.name }))} style={{ minWidth: 160 }} />}{site && segment === 'keys' && <Tooltip title={`每 ${refreshEvery.keys / 1000} 秒重新读取一次调用 Key（含日志倍率），取最新一次日志匹配到的倍率`}><Switch checked={autoRefresh} onChange={setAutoRefresh} checkedChildren="自动刷新" unCheckedChildren="手动刷新" /></Tooltip>}</Space>
      </div>
      <div className="table-panel">
        {!site ? <Table<Site> rowKey="id" loading={sites.isPending} dataSource={sites.data?.filter(s => matches(s.name + ' ' + s.baseUrl, s.enabled))} scroll={{ x: 920 }} pagination={{ pageSize: 15 }} columns={[
          { title: '站点', render: (_, s) => <div className="site-cell"><span className={'platform-avatar ' + (s.platform === 'sub2api' ? 'purple' : '')}>{s.platform === 'sub2api' ? 'S' : 'N'}</span><div><Button type="link" onClick={() => navigate(new URLSearchParams({ siteId: String(s.id) }))}>{s.name}</Button><div className="muted">{s.baseUrl}</div></div></div> },
          { title: '平台', render: (_, s) => <Tag>{s.platform}</Tag> }, { title: '账号', dataIndex: 'accountCount' }, { title: 'Key', dataIndex: 'keyCount' },
          // 总余额必须带「什么时候拿到的」：余额是同步快照的聚合，一个账号停滞就足以让
          // 合计失去时效，所以时间取参与合计的账号里最早的一次快照。
          { title: '总余额', width: 172, render: (_, s) => s.balance == null
            ? <Tooltip title="还没有账号同步过上游余额"><span className="muted">—</span></Tooltip>
            : <Tooltip title={`${s.balanceAccounts}/${s.accountCount} 个账号已同步上游余额；时间取其中最早的一次快照`}><div>
                <div className="balance-cost"><span>${s.balance.toFixed(2)}</span>{s.balanceAccounts < s.accountCount && <span className="cost-partial" title="部分账号尚未同步">*</span>}</div>
                <div className="muted">{s.balanceSyncedAt ? `同步于 ${formatTime(s.balanceSyncedAt)}` : '同步时间未知'}</div>
              </div></Tooltip> },
          { title: '今日消耗', width: 130, render: (_, s) => s.todayCost == null ? <span className="muted">—</span> : <Tooltip title={s.todayCostPartial ? '部分账号尚未同步，合计不含未同步账号' : '本站点所有账号今日消耗合计'}><span className="cost-red">${s.todayCost.toFixed(2)}</span>{s.todayCostPartial && <span className="cost-partial">*</span>}</Tooltip> },
          { title: '状态', render: (_, s) => <Switch checked={s.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/sites/${s.id}`, enabled })} /> },
          { title: '操作', key: 'ops', fixed: 'right', width: 176, className: 'table-action-cell', render: (_, s) => <Space size={10} wrap={false}><Button type="link" onClick={() => navigate(new URLSearchParams({ siteId: String(s.id), segment: 'accounts' }))}>管理</Button><Button type="link" onClick={() => setEditing(s)}>编辑</Button><Popconfirm title="删除此站点？" description={`将删除 ${s.accountCount} 个账号、${s.keyCount} 个调用 Key，并从路由中移除对应候选；空自动路由会保留，等待新来源探测通过后恢复。不会删除上游账号与 Key。`} okText="删除站点" cancelText="取消" onConfirm={() => removeSite.mutate(s.id)}><Button type="link" danger disabled={removeSite.isPending}>删除</Button></Popconfirm></Space> },
        ]} /> : segment === 'accounts' ? <Table<Account> rowKey="id" loading={accounts.isPending} dataSource={accounts.data?.filter(a => matches(a.name, a.enabled))} scroll={{ x: 820 }} columns={[
          { title: '账号', dataIndex: 'name' }, { title: '管理凭证', render: (_, a) => <Tag color={a.hasManagementToken ? 'green' : 'default'}>{a.hasManagementToken ? '已加密保存' : '未配置'}</Tag> },
          { title: '余额 / 今日消耗', width: 200, render: (_, a) => <div><div className="balance-cost"><span>{a.balance == null ? '—' : `$${a.balance.toFixed(2)}`}</span><Tooltip title={a.todayCost == null ? '该账号尚未同步消耗' : '今日消耗（最近一次上游同步）'}><span className="cost-red">{a.todayCost == null ? '—' : `-$${a.todayCost.toFixed(2)}`}</span></Tooltip></div><div className="muted">{a.costSyncedAt ? `同步于 ${formatTime(a.costSyncedAt)}` : '尚未同步上游'}</div></div> },
          { title: 'Key 数量', dataIndex: 'keyCount' },
          { title: '状态', render: (_, a) => <Switch checked={a.enabled} checkedChildren="启用" unCheckedChildren="禁用" loading={toggle.isPending} onChange={enabled => toggle.mutate({ path: `/accounts/${a.id}`, enabled })} /> },
          { title: '操作', key: 'ops', fixed: 'right', width: 296, className: 'table-action-cell', render: (_, a) => <Space size={10} wrap={false}><Button type="link" onClick={() => { navigate(new URLSearchParams({ siteId: String(siteId), segment: 'keys' })); setAccountFilter(a.id); }}>查看 Key</Button><Button type="link" onClick={() => setManagementAccount(a)}>同步与设置</Button><Button type="link" onClick={() => setEditing(a)}>编辑</Button><Button type="link" danger={a.enabled} disabled={toggle.isPending} onClick={()=>toggle.mutate({path:`/accounts/${a.id}`,enabled:!a.enabled})}>{a.enabled?'禁用':'启用'}</Button><Tooltip title="删除本地账号及其 Key，并从路由中移除对应候选"><span><Popconfirm title="删除此账号？" description={`将删除该账号及 ${a.keyCount} 个调用 Key，并从路由中移除对应候选；空自动路由会保留，等待新来源探测通过后恢复。不会删除上游账号与 Key。`} okText="删除账号" cancelText="取消" onConfirm={()=>removeAccount.mutate(a.id)}><Button type="link" danger disabled={removeAccount.isPending}>删除</Button></Popconfirm></span></Tooltip></Space> },
        ]} /> : <div className="key-groups">
          {keyGroups.length === 0 ? <Empty description={keyFilterActive ? '没有匹配的调用 Key' : '该站点还没有账号'} /> : keyGroups.map(({ account, keys: rows }) => {
            const enabled = rows.filter(k => k.enabled).length;
            const isCollapsed = !!collapsed[account.id];
            return <Card key={account.id} size="small" className="key-group-card" title={<Space wrap size={8}><strong>{account.name}</strong>{account.enabled ? <Tag color="green">启用</Tag> : <Tag>已停用</Tag>}<span className="muted">{rows.length} 个 Key · {enabled} 个启用</span>{account.balance != null && <span className="muted">余额 ${account.balance.toFixed(2)}</span>}{account.todayCost != null && <span className="cost-red">今日 -${account.todayCost.toFixed(2)}</span>}</Space>}
              extra={<Space size={4} wrap={false}><Button type="link" size="small" onClick={() => setManagementAccount(account)}>同步与设置</Button><Button type="link" size="small" onClick={() => { form.resetFields(); form.setFieldsValue({ accountId: account.id, isDefault: false }); setCreateKind('key'); }}>添加 Key</Button><Button type="link" size="small" onClick={() => setCollapsed(c => ({ ...c, [account.id]: !c[account.id] }))}>{isCollapsed ? '展开' : '收起'}</Button></Space>}>
              {!isCollapsed && (rows.length ? <Table<KeyRow> rowKey="id" size="small" loading={keys.isPending} dataSource={rows} pagination={false} scroll={{ x: 1302 }} columns={keyColumns} /> : <Empty description="该账号还没有调用 Key" />)}
            </Card>;
          })}
        </div>}
      </div>
      {site && <Alert className="section-note" type={site.enabled ? 'info' : 'warning'} showIcon title={site.enabled ? '账号和调用 Key 分开管理' : '站点已停用'} description="管理凭证不作为调用 Key 使用。模型禁用名单独立保存在每个 Key 下，停用上级不会改写下级开关。" />}
    </>}
    <Modal title={`${managementAccount?.name ?? ''} · 上游同步与配置`} open={!!managementAccount && !!site} onCancel={() => setManagementAccount(null)} width={1100} footer={null} destroyOnHidden>
      {managementAccount && site && <AccountManagement key={managementAccount.id} account={accounts.data?.find(a=>a.id===managementAccount.id) ?? managementAccount} site={site} />}
    </Modal>
    {editing && !('baseUrl' in editing) && <EditConnection value={editing} onClose={()=>setEditing(null)} onSaved={()=>{invalidate();setEditing(null);}} />}
    {(createKind === 'site' || editing && 'baseUrl' in editing) && <SiteEditor site={editing && 'baseUrl' in editing ? editing : undefined} onClose={()=>{setCreateKind(null);setEditing(null);}} onSaved={id=>{invalidate();setCreateKind(null);setEditing(null);if(!editing)navigate(new URLSearchParams({siteId:String(id)}));}} />}
    <Modal title={`${currentModel?.account.name ?? ''} / ${currentModel?.name ?? ''} · Key 管理`} open={!!modelKey && !!site} onCancel={closeKey} width={1120} footer={null} destroyOnHidden mask={{ closable: false }}>
      {currentModel && site && <Tabs key={currentModel.id} activeKey={keyTab} onChange={changeKeyTab} destroyOnHidden items={[
        { key: 'models', label: '模型目录与排除', children: <ModelPanel token={currentModel} active={site.enabled && currentModel.account.enabled} /> },
        { key: 'pool', label: '自动维护与探测', children: <ModelPool tokenId={currentModel.id} onDirtyChange={setPoolDirty} /> },
        { key: 'billing', label: '计费与并发', children: <TokenGateway token={currentModel} /> },
      ]} />}
    </Modal>
    <Modal title="完整密钥" open={!!revealed} onCancel={() => setRevealed('')} footer={<Button type="primary" onClick={() => setRevealed('')}>完成</Button>} destroyOnHidden width={520}>
      <Alert type="info" showIcon title="浏览器没有允许直接写入剪贴板，请手动复制" />
      <Typography.Paragraph copyable={{ text: revealed }} style={{ overflowWrap: 'anywhere', fontFamily: 'Consolas,monospace', marginTop: 12 }}>{revealed}</Typography.Paragraph>
    </Modal>
    {groupCreatorFor && <KeyGroupCreator accountId={groupCreatorFor.id} accountName={groupCreatorFor.name} onClose={()=>setGroupCreatorFor(null)} onSaved={invalidate} />}
    {keyEditing && <KeyEditor token={keyEditing} upstreamEditable={!!site && site.platform === 'sub2api' && site.enabled && keyEditing.upstreamId > 0 && !!accounts.data?.find(a => a.id === keyEditing.accountId)?.enabled && !!accounts.data?.find(a => a.id === keyEditing.accountId)?.hasManagementToken} onClose={()=>setKeyEditing(null)} onSaved={()=>{invalidate();setKeyEditing(null);}} />}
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
