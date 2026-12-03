import { Alert, Button, Empty, Table, Tag } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { api, type SyncJob } from '../api';

export default function Logs(){
  const jobs=useQuery({queryKey:['sync-jobs'],queryFn:()=>api<SyncJob[]>('/sync-jobs')});const labels:Record<string,[string,string]>={complete:['完整','green'],partial:['部分完成','orange'],running:['采集中','blue'],pending:['待采集','default']};
  return <><div className="page-heading"><div><div className="eyebrow">CALL LOG COLLECTION</div><h1>调用日志</h1><p>完整性优先：只有采完全部分页，才能标记同步完成。</p></div><Button icon={<ReloadOutlined/>} loading={jobs.isFetching} onClick={()=>jobs.refetch()}>刷新状态</Button></div><Alert type="info" showIcon title="采集内核已建立，上游日志接口待接入" description="当前已实现分页遍历、事务化检查点、断点续采和去重，并通过模拟上游验证。这里暂不提供真实采集入口；后续将按 Sub2API / New API 的日志权限与分页接口分别接入。"/>{jobs.error&&<Alert type="error" showIcon title={jobs.error.message}/>}<div className="table-panel section-note"><Table<SyncJob> rowKey="id" loading={jobs.isPending} dataSource={jobs.data} scroll={{x:780}} locale={{emptyText:<Empty description="暂无日志采集任务"/>}} columns={[{title:'采集任务',dataIndex:'id'},{title:'采集范围',dataIndex:'scope'},{title:'完整性',dataIndex:'status',render:(v:string)=><Tag color={labels[v]?.[1]||'default'}>{labels[v]?.[0]||v}</Tag>},{title:'已采页数',dataIndex:'pages'},{title:'读取记录',dataIndex:'read'},{title:'新增记录',dataIndex:'inserted'},{title:'异常原因',dataIndex:'errorCode',render:(v:string)=>v||'—'}]}/></div></>;
}
