import { useState } from 'react';
import { App, Alert, Button, Card, Empty, Form, Input, InputNumber, Modal, Drawer, Select, Tag } from 'antd';
import { ArrowRightOutlined, BranchesOutlined, CheckCircleFilled, CloseCircleFilled, MinusCircleOutlined, PlusOutlined, PlayCircleOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Site, type Account, type AccountToken, type Route, type Decision, type TokenModelCatalog } from '../api';

import RouteGateway from './RouteGateway';

type KeyOption = { site: Site; account: Account; token: AccountToken };

function ModelSelect({ tokenId, value, onChange }: { tokenId?: number; value?: string; onChange?: (value: string) => void }) {
  const catalog = useQuery({ queryKey: ['token-models', tokenId], queryFn: () => api<TokenModelCatalog>(`/tokens/${tokenId}/models`), enabled: !!tokenId });
  return <Select showSearch optionFilterProp="label" value={value} onChange={onChange} disabled={!tokenId || !!catalog.error} loading={!!tokenId && catalog.isPending}
    placeholder={catalog.error ? catalog.error.message : '选择已启用的上游模型'} options={catalog.data?.models.map(name => ({ value: name, label: name }))}
    notFoundContent={catalog.error ? catalog.error.message : '无已启用模型，请先到 Key 模型管理中刷新并启用'} />;
}

export default function Routing() {
  const routes = useQuery({ queryKey: ['routes'], queryFn: () => api<Route[]>('/routes') });
  const [gatewayOpen, setGatewayOpen] = useState(false);
  const [selected, setSelected] = useState<number | null>(null);
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm();
  const { message } = App.useApp();
  const client = useQueryClient();
  const keyOptions = useQuery({
    queryKey: ['key-options'],
    queryFn: async () => {
      const sites = await api<Site[]>('/sites');
      const options: KeyOption[] = [];
      for (const site of sites) {
        const accounts = await api<Account[]>('/sites/' + site.id + '/accounts');
        for (const account of accounts) {
          const tokens = await api<AccountToken[]>('/accounts/' + account.id + '/tokens');
          for (const token of tokens) options.push({ site, account, token });
        }
      }
      return options;
    },
  });
  const active = routes.data?.find(v => v.id === selected) || routes.data?.[0];
  const decision = useQuery({ queryKey: ['decision', active?.id], queryFn: () => api<Decision>('/routes/' + active!.id + '/preview', { method: 'POST' }), enabled: !!active });
  const create = useMutation({
    mutationFn: (v: unknown) => api<{ id: number }>('/routes', { method: 'POST', body: JSON.stringify(v) }),
    onSuccess: ({ id }) => { client.invalidateQueries({ queryKey: ['routes'] }); setSelected(id); setOpen(false); form.resetFields(); message.success('路由已创建'); },
    onError: e => message.error(e.message),
  });
  const err = routes.error || keyOptions.error || decision.error;
  return <>
    <div className="page-heading"><div><div className="eyebrow">ROUTING WORKSPACE</div><h1>路由工作台</h1><p>每条候选明确绑定站点、账号和账号下的一个调用 Key。</p></div><Button type="primary" icon={<PlusOutlined />} onClick={() => setOpen(true)}>新建模型路由</Button></div>
    {err && <Alert type="error" showIcon title={err.message} />}
    <div className="routing-workspace">
      <aside className="route-rail"><div className="rail-heading"><span>模型路由</span><Tag>{routes.data?.length || 0}</Tag></div>
        {routes.isPending ? <Card loading /> : routes.data?.length ? routes.data.map(route => <button className={'route-select ' + (route.id === active?.id ? 'active' : '')} key={route.id} onClick={() => setSelected(route.id)}><BranchesOutlined /><div><strong>{route.name}</strong><span>{route.channels.length} 个 Key 候选 · {route.strategy === 'priority' ? '顺序优先' : '轮询'}</span></div><span className={'status-dot ' + (route.enabled ? '' : 'off')} /></button>) : <div className="rail-empty">尚未配置路由<br />先创建一个模型入口</div>}
      </aside>
      <section className="route-canvas">{active ? <>
        <div className="route-canvas-head"><div><Tag color="green">对外模型入口</Tag><h2>{active.name}</h2><p>候选身份显示到具体账号和 Key，停用状态按层级解释。</p></div><div><Button onClick={() => setGatewayOpen(true)}>调度、协议与价格</Button><Button icon={<PlayCircleOutlined />} loading={decision.isFetching} onClick={() => decision.refetch()}>重新预演</Button></div></div>
        <div className="entry-node"><span className="entry-icon"><BranchesOutlined /></span><div><strong>{active.name}</strong><span>{active.strategy === 'priority' ? '按顺位选择可用 Key' : '在配置的 Key 候选间轮询'}</span></div><Tag>{active.enabled ? '启用' : '停用'}</Tag></div>
        <div className="connector"><span /></div><div className="candidate-heading"><span>账号 Key 候选</span><span>按优先级升序排列</span></div>
        <div className="candidate-list">{decision.data?.candidates.map((candidate, i) => <div key={candidate.tokenId + ':' + candidate.upstreamModel} className={'candidate-node ' + (candidate.eligible ? '' : 'disabled')}>
          <span className="candidate-rank">{String(i + 1).padStart(2, '0')}</span><span className={'platform-avatar ' + (candidate.platform === 'sub2api' ? 'purple' : '')}>{candidate.platform === 'sub2api' ? 'S' : 'N'}</span>
          <div className="candidate-main"><strong>{candidate.siteName} / {candidate.accountName}</strong><span>{candidate.tokenName} · {candidate.upstreamModel}</span></div><Tag color={candidate.eligible ? 'green' : 'default'}>{candidate.eligible ? '可参与' : '已排除'}</Tag><span className="candidate-priority">顺位 {candidate.priority}</span>
        </div>)}</div>
      </> : <div className="canvas-empty"><BranchesOutlined /><h2>从一个模型入口开始</h2><p>选择每个上游账号下具有相应模型权限的调用 Key。</p><Button type="primary" onClick={() => setOpen(true)}>创建模型路由 <ArrowRightOutlined /></Button></div>}</section>
      <aside className="decision-panel"><div className="rail-heading">选路解释</div>{active ? <>
        <div className="decision-summary"><span className="eyebrow">CURRENT STRATEGY</span><h3>{active.strategy === 'priority' ? '顺序优先' : '轮询'}</h3><p>路由绑定具体账号 Key；站点、账号和 Key 的启停状态分别参与候选检查。</p></div>
        <div className="decision-reasons">{decision.data?.candidates.map(c => <div key={c.tokenId + ':' + c.upstreamModel}><span className={c.eligible ? 'reason-ok' : 'reason-off'}>{c.eligible ? <CheckCircleFilled /> : <CloseCircleFilled />}</span><div><strong>{c.siteName} / {c.accountName} / {c.tokenName}</strong><p>{c.reason}</p></div></div>)}</div>
        <Alert type="info" showIcon title="配置预演" description="预演检查站点、账号、Key 和模型禁用策略。实际调用还会检查计费类型、协议、授权、倍率、额度与冷却。请打开“调度、协议与价格”按下游 Key 预演。" />
      </> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="选择路由后查看账号 Key 候选" />}</aside>
    </div>
    <Drawer title={(active?.name || '') + ' · 运行时调度'} width={1100} open={gatewayOpen} onClose={() => setGatewayOpen(false)} destroyOnHidden>{active && <RouteGateway key={active.id} route={active}/>}</Drawer>
    <Modal title="新建模型路由" width={780} open={open} onCancel={() => setOpen(false)} onOk={() => form.submit()} confirmLoading={create.isPending} okText="创建路由" destroyOnHidden>
      <Form form={form} layout="vertical" initialValues={{ strategy: 'priority', channels: [{ priority: 10 }] }} onFinish={v => create.mutate(v)}>
        <div className="form-two"><Form.Item label="对外模型名称" name="name" rules={[{ required: true, message: '请填写模型名称' }, { pattern: /^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$/, message: '模型名称格式无效' }]}><Input placeholder="例如 claude-sonnet" /></Form.Item>
          <Form.Item label="路由策略" name="strategy" rules={[{ required: true }]}><Select options={[{ value: 'priority', label: '顺序优先' }, { value: 'round_robin', label: '轮询' }]} /></Form.Item></div>
        {keyOptions.data?.length === 0 && <Alert type="warning" showIcon title="请先添加账号和调用 Key，再创建路由" />}
        <Form.List name="channels" rules={[{ validator: async (_, v) => { if (!v?.length) throw new Error('请至少配置一个候选'); } }]}>{(fields, { add, remove }, { errors }) => <>
          <div className="form-section-title">选择具体账号 Key 与对应模型（先在“站点与账号 → 管理模型”启用目标模型）</div>
          {fields.map(({ key, name, ...rest }) => <div className="channel-form" key={key}>
            <Form.Item {...rest} name={[name, 'tokenId']} rules={[{ required: true, message: '请选择 Key' }]}><Select onChange={() => form.setFieldValue(['channels', name, 'upstreamModel'], undefined)} showSearch optionFilterProp="label" placeholder="站点 / 账号 / Key" loading={keyOptions.isPending} options={keyOptions.data?.map(({ site, account, token }) => ({ value: token.id, label: site.name + ' / ' + account.name + ' / ' + token.name, disabled: !site.enabled || !account.enabled || !token.enabled || !token.hasKey }))} /></Form.Item>
            <Form.Item noStyle shouldUpdate={(prev, next) => prev.channels?.[name]?.tokenId !== next.channels?.[name]?.tokenId}>
              {({ getFieldValue }) => <Form.Item {...rest} name={[name, 'upstreamModel']} rules={[{ required: true, message: '请选择此 Key 已启用的模型' }]}><ModelSelect tokenId={getFieldValue(['channels', name, 'tokenId'])} /></Form.Item>}
            </Form.Item>
            <Form.Item {...rest} name={[name, 'priority']} rules={[{ required: true }]}><InputNumber min={0} max={10000} placeholder="顺位" /></Form.Item>
            <Button type="text" aria-label="移除候选" icon={<MinusCircleOutlined />} onClick={() => remove(name)} />
          </div>)}
          <Form.ErrorList errors={errors} /><Button type="dashed" block icon={<PlusOutlined />} onClick={() => add({ priority: (fields.length + 1) * 10 })}>添加账号 Key 候选</Button>
        </>}</Form.List>
      </Form>
    </Modal>
  </>;
}
