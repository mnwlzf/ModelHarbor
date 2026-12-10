import {useState} from 'react';
import {Alert,Space,Table,Tag} from 'antd';
import {useQuery} from '@tanstack/react-query';
import {api,type BillingScope,type BillingScopePage} from '../../api';
import {formatTime} from '../../time';
const status:Record<string,string>={scanning:'本轮继续翻页',waiting:'等待下一轮',inactive:'已无活动范围',retrying:'等待重试',boundary_missing:'未找到原检查点'};
function Position({time,id}:{time:string;id:number}){return id?<span>{formatTime(time)}<div className="muted">日志 ID {id}</div></span>:<span>尚未建立</span>}
export default function BillingScopes({accountId}:{accountId:number}){
 const[page,setPage]=useState(1);
 const q=useQuery({queryKey:['billing-scopes',accountId,page],queryFn:()=>api<BillingScopePage>('/accounts/'+accountId+'/billing-scopes?page='+page+'&pageSize=20'),refetchInterval:15000});
 return <Space orientation="vertical" size={12} style={{width:'100%'}}><Alert type="info" showIcon title="按模型 / 日期独立检查点" description="每5分钟启动下一轮，轮内逐页续扫；至少间隔1分钟加抖动，每页都受账号/同源小时预算和防护退避约束。时间与ID同时对上才算命中；pending=0不代表翻页已完成。"/>
 {q.error&&<Alert type="error" title={q.error.message}/>}
 <Table<BillingScope> size="small" loading={q.isPending} rowKey={v=>v.day+':'+v.model} dataSource={q.data?.items||[]} scroll={{x:1200}} pagination={{current:page,pageSize:20,total:q.data?.total,showSizeChanger:false,onChange:setPage}} columns={[
 {title:'模型 / UTC日期',render:(_,v)=><>{v.model}<div className="muted">{v.day}</div></>},
 {title:'本轮状态',render:(_,v)=><><Tag color={v.status==='boundary_missing'?'orange':v.status==='scanning'?'blue':'default'}>{status[v.status]||v.status}</Tag>{v.lastError&&<div className="muted">{v.lastError==='checkpoint_missing'?'已到末页仍未找到，保留旧检查点；30分钟后重试':v.lastError}</div>}</>},
 {title:'待取页 / 页大小',render:(_,v)=><>{v.page} / {v.pageSize}<div className="muted">{v.total<0?'尚未读取本轮总数':'本轮已见总数 '+v.total}</div></>},
 {title:'上轮已完成检查点',render:(_,v)=><Position time={v.checkpointAt} id={v.checkpointId}/>},
 {title:'本轮冻结头部',render:(_,v)=><Position time={v.headAt} id={v.headId}/>},
 {title:'当前已读取位置',render:(_,v)=><Position time={v.tailAt} id={v.tailId}/>},
 {title:'完成轮数',dataIndex:'completedRounds'},
 {title:'任务计划时间',render:(_,v)=><>{formatTime(v.nextAt)}<div className="muted">仍需满足账号/同源访问门</div></>}
 ]}/></Space>;
}
