import { Alert, App, Button, Card, Empty, Input, Modal, Space, Table, Tag, Tooltip } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { api } from '../../api';
import { formatTime } from '../../time';

type GroupStatus = { groupId: number; name: string; platform: string; status: string; rate: number | null; subscriptionType: string; keyCount: number };
type Catalog = { groups: GroupStatus[]; requiresSync: boolean; syncedAt: string };
type BulkResult = { created: { groupId: number; groupName: string; upstreamId: number }[]; failed: { groupName: string; reason: string }[]; skipped: string[]; enabledLocal: number; syncWarning?: string };

export default function KeyGroupCreator({ accountId, accountName, onClose, onSaved }: { accountId: number; accountName: string; onClose: () => void; onSaved: () => void }) {
  const { message } = App.useApp();
  const client = useQueryClient();
  const [selected, setSelected] = useState<number[]>([]);
  const [prefix, setPrefix] = useState('');
  const catalog = useQuery({ queryKey: ['key-groups', accountId], queryFn: () => api<Catalog>(`/accounts/${accountId}/key-groups`) });
  const groups = catalog.data?.groups ?? [];
  const missing = groups.filter(g => g.keyCount === 0);
  const create = useMutation({
    mutationFn: (body: { groupIds?: number[]; createMissing?: boolean; namePrefix?: string }) =>
      api<BulkResult>(`/accounts/${accountId}/keys/bulk`, { method: 'POST', body: JSON.stringify(body) }),
    onSuccess: result => {
      const parts = [`创建 ${result.created.length} 个`];
      if (result.enabledLocal) parts.push(`本地已启用 ${result.enabledLocal} 个`);
      if (result.skipped.length) parts.push(`跳过已有 ${result.skipped.length} 个`);
      if (result.failed.length) parts.push(`失败 ${result.failed.length} 个`);
      const text = parts.join('，');
      if (result.failed.length) message.warning(`${text}；${result.failed[0].groupName}：${result.failed[0].reason}`, 8);
      else message.success(text);
      if (result.syncWarning) message.warning(result.syncWarning, 8);
      client.invalidateQueries({ queryKey: ['key-groups', accountId] });
      client.invalidateQueries({ queryKey: ['site-keys'] });
      client.invalidateQueries({ queryKey: ['account-tokens'] });
      onSaved();
    },
    onError: e => message.error(e.message),
  });
  const busy = create.isPending || catalog.isFetching;
  return <Modal title={`按上游分组创建调用 Key · ${accountName}`} open width={880} onCancel={onClose} footer={<Space><Button onClick={onClose} disabled={create.isPending}>关闭</Button><Button disabled={!missing.length || busy} onClick={() => create.mutate({ createMissing: true, namePrefix: prefix.trim() || undefined })}>一键创建缺失（{missing.length}）</Button><Button type="primary" disabled={!selected.length || busy} loading={create.isPending} onClick={() => create.mutate({ groupIds: selected, namePrefix: prefix.trim() || undefined })}>创建选中（{selected.length}）</Button></Space>} destroyOnHidden>
    <Alert type="info" showIcon style={{ marginBottom: 12 }} title="按分组查看 Key 覆盖情况" description="上游每个分组需要各自的调用 Key。红色“缺失”表示该分组还没有 Key，可一键补齐；已存在的分组不会重复创建。创建后会自动同步并把新 Key 启用。" />
    {catalog.error && <Alert type="error" showIcon title={catalog.error.message} />}
    {catalog.data?.requiresSync && <Alert type="warning" showIcon style={{ marginBottom: 12 }} title="尚未同步上游数据" description="请先到账号“同步与设置”执行一次同步，本页才能列出分组与已有 Key。" />}
    <Space style={{ marginBottom: 12 }} wrap>
      <Input addonBefore="名称前缀" placeholder="可选，如 workbuddy" value={prefix} onChange={e => setPrefix(e.target.value)} allowClear style={{ width: 320 }} maxLength={60} />
      <Button size="small" onClick={() => setSelected(missing.map(g => g.groupId))} disabled={!missing.length}>选中全部缺失</Button>
      <Button size="small" onClick={() => setSelected([])} disabled={!selected.length}>清空选择</Button>
      {catalog.data?.syncedAt && <span className="muted">数据时间：{formatTime(catalog.data.syncedAt)}</span>}
    </Space>
    <Table<GroupStatus> rowKey="groupId" size="small" loading={catalog.isPending} dataSource={groups} pagination={{ pageSize: 10 }} scroll={{ x: 720 }}
      rowSelection={{ selectedRowKeys: selected, onChange: keys => setSelected(keys.map(Number)), getCheckboxProps: g => ({ disabled: g.keyCount > 0 }) }}
      locale={{ emptyText: <Empty description={catalog.data?.requiresSync ? '同步后显示分组' : '上游没有可用分组'} /> }}
      columns={[
        { title: '分组', render: (_, g) => <Space size={6} wrap={false}><span className="token-group-name">{g.name}</span>{g.platform && <Tag>{g.platform}</Tag>}{g.rate !== null && <Tag color="blue">×{g.rate}</Tag>}</Space> },
        { title: '状态', width: 90, render: (_, g) => <Tag color={g.status === 'active' ? 'green' : 'default'}>{g.status === 'active' ? '可用' : '停用'}</Tag> },
        { title: '计费', width: 90, render: (_, g) => <span className="muted">{g.subscriptionType || '—'}</span> },
        { title: 'Key 覆盖', width: 130, render: (_, g) => g.keyCount > 0 ? <Tag color="green">已有 {g.keyCount} 个</Tag> : <Tag color="red">缺失</Tag> },
        { title: '说明', width: 150, render: (_, g) => g.keyCount === 0 ? <span className="muted">可创建</span> : <span className="muted">已存在，不重复创建</span> },
      ]} />
    <div style={{ marginTop: 12 }}>
      <Card size="small" title="说明">
        <ul style={{ margin: 0, paddingLeft: 18, fontSize: 12, lineHeight: 1.9 }}>
          <li>Key 名称默认为分组名，可加前缀（前缀-分组名）。</li>
          <li>创建成功后自动同步并启用新建的本地 Key；未创建成功的分组会在提示中列出原因。</li>
          <li>新增 Key 需经目录刷新与协议探测后才会自动进入模型路由。</li>
        </ul>
      </Card>
    </div>
  </Modal>;
}
