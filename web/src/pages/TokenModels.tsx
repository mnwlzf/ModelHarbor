import { useMemo, useState } from 'react';
import { App, Alert, Button, Checkbox, Empty, Input, Select, Space, Switch, Table, Tag } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type AccountToken, type TokenModel, type TokenModelCatalog } from '../api';

export default function ModelPanel({ token, active }: { token: AccountToken; active: boolean }) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const [search, setSearch] = useState('');
  const [filter, setFilter] = useState('all');
  const [selected, setSelected] = useState<React.Key[]>([]);
  const [manual, setManual] = useState('');
  const [allowNew, setAllowNew] = useState(false);
  const queryKey = ['token-models', token.id];
  const catalog = useQuery({ queryKey, queryFn: () => api<TokenModelCatalog>(`/tokens/${token.id}/models`) });
  const invalidate = () => {
    client.invalidateQueries({ queryKey: ['decision'] });
    client.invalidateQueries({ queryKey: ['routes'] });
  };
  const refresh = useMutation({
    onMutate: async () => { await client.cancelQueries({ queryKey }); },
    mutationFn: () => api<TokenModelCatalog>(`/tokens/${token.id}/models`, { method: 'POST', body: JSON.stringify({ enableNew: allowNew }) }),
    onSuccess: data => { client.setQueryData(queryKey, data); setSelected([]); invalidate(); message.success('目录已刷新，原有模型开关保持不变'); },
    onError: e => message.error(e.message),
  });
  const update = useMutation({
    mutationFn: ({ models, enabled }: { models: string[]; enabled: boolean }) => api<TokenModelCatalog>(`/tokens/${token.id}/models`, { method: 'PATCH', body: JSON.stringify({ models, enabled }) }),
    onSuccess: () => { client.invalidateQueries({ queryKey }); invalidate(); setSelected([]); setManual(''); message.success('模型策略已保存'); },
    onError: e => message.error(e.message),
  });
  const entries = catalog.data?.entries ?? [];
  const filtered = useMemo(() => entries.filter(m => m.name.toLowerCase().includes(search.toLowerCase()) &&
    (filter === 'all' || (filter === 'enabled' && m.enabled) || (filter === 'disabled' && !m.enabled) || (filter === 'missing' && !m.available))), [entries, search, filter]);
  const busy = update.isPending || refresh.isPending;
  const canRefresh = active && token.enabled && token.hasKey;
  const enabled = entries.filter(m => m.enabled && m.available).length;
  const disabled = entries.filter(m => !m.enabled).length;
  const addExclusions = () => {
    const names = [...new Set(manual.split(/[\s,，]+/).map(s => s.trim()).filter(Boolean))];
    if (!names.length || names.length > 1000 || names.some(name => !/^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$/.test(name))) {
      message.error('请填写 1–1000 个有效模型 ID，以换行或逗号分隔'); return;
    }
    update.mutate({ models: names, enabled: false });
  };
  return <div className="model-manager">
    <Alert type="info" showIcon title="先管理模型，再安排探测" description="刷新只读取上游模型目录，不执行模型调用。禁用是本 Key 的持久化排除策略，刷新不会重新启用；后续探测与路由会排除禁用模型。" />
    {!canRefresh && <Alert type="warning" showIcon title="站点、账号或 Key 已停用，仍可管理本地模型策略，但暂不能刷新上游目录" />}
    <div className="model-summary"><Tag>已记录 {entries.length}</Tag><Tag color="green">可探测 {enabled}</Tag><Tag color="default">已禁用 {disabled}</Tag><Tag color="orange">上游未列出 {entries.filter(m => !m.available).length}</Tag></div>
    <div className="model-toolbar">
      <Space wrap><Button icon={<ReloadOutlined />} loading={refresh.isPending} disabled={!canRefresh || update.isPending || catalog.isFetching} onClick={() => refresh.mutate()}>刷新上游目录</Button>
        <Checkbox checked={allowNew} disabled={busy} onChange={e => setAllowNew(e.target.checked)}>自动启用新发现模型</Checkbox></Space>
      <span className="muted">默认新模型待启用，避免目录残留直接进入探测</span>
    </div>
    {catalog.error && <Alert type="error" showIcon title={catalog.error.message} />}
    <div className="model-toolbar">
      <Input.Search aria-label="搜索模型 ID" placeholder="搜索模型 ID" value={search} onChange={e => setSearch(e.target.value)} allowClear style={{ maxWidth: 320 }} />
      <Select aria-label="模型状态筛选" value={filter} onChange={setFilter} options={[{ value: 'all', label: '全部模型' }, { value: 'enabled', label: '已启用' }, { value: 'disabled', label: '已禁用' }, { value: 'missing', label: '上游未列出' }]} />
    </div>
    <Space wrap className="model-batch"><span>已选 {selected.length} 项</span><Button disabled={!selected.length || busy || catalog.isFetching} onClick={() => update.mutate({ models: selected.map(String), enabled: false })}>禁用所选</Button><Button disabled={!selected.length || busy || catalog.isFetching} onClick={() => update.mutate({ models: selected.map(String), enabled: true })}>启用所选</Button><Button type="text" disabled={!selected.length} onClick={() => setSelected([])}>清空选择</Button></Space>
    <Table<TokenModel> rowKey="name" loading={catalog.isFetching} dataSource={filtered} size="small" scroll={{ x: 610 }} pagination={{ pageSize: 20, showSizeChanger: false, showTotal: total => `共 ${total} 个模型` }}
      rowSelection={{ selectedRowKeys: selected, onChange: setSelected, preserveSelectedRowKeys: false, getCheckboxProps: () => ({ disabled: busy }) }}
      locale={{ emptyText: <Empty description={entries.length ? '没有符合筛选条件的模型' : '暂无本地模型目录：可先填写排除名单，再刷新目录'} /> }}
      columns={[
        { title: '模型 ID', dataIndex: 'name', render: name => <span className="model-id">{name}</span> },
        { title: '上游目录', width: 130, render: (_, m) => <Tag color={m.available ? 'blue' : 'default'}>{m.available ? '已列出' : '未列出 / 预设'}</Tag> },
        { title: '参与状态', width: 130, render: (_, m) => <Tag color={!m.enabled ? 'default' : m.available ? 'green' : 'orange'}>{!m.enabled ? '已禁用' : m.available ? '允许探测' : '等待上游列出'}</Tag> },
        { title: '模型开关', width: 100, render: (_, m) => <Switch checked={m.enabled} checkedChildren="启用" unCheckedChildren="禁用" disabled={busy || catalog.isFetching} onChange={value => update.mutate({ models: [m.name], enabled: value })} /> },
      ]} />
    <section className="model-exclusions"><strong>提前排除已下架模型</strong><p className="muted">即使尚未刷新目录，也可录入完整模型 ID。上游之后再次列出时仍保持禁用；仅影响当前 Key。</p>
      <Input.TextArea aria-label="预先禁用模型名单" rows={3} value={manual} onChange={e => setManual(e.target.value)} placeholder={'old-model-a\nretired-model-b'} disabled={busy} />
      <Button style={{ marginTop: 12 }} disabled={!manual.trim() || busy || catalog.isFetching} loading={update.isPending} onClick={addExclusions}>保存为禁用名单</Button>
    </section>
    <Alert type="warning" showIcon title="允许探测不代表已验证可用" description="实际模型探测执行器尚未接入。此处维护探测候选目录与排除策略；被上游删除的模型不会进入候选，但人工开关会保留。" />
  </div>;
}
