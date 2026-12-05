import {useState} from 'react';
import {Alert,App,Button,Card,Empty,Select,Space,Table,Tag,Tooltip,Typography} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,protocolOptions,reasonText,type GatewayCandidate,type GatewayCooldown,type Route,type RouteHealthResult} from '../api';
const scopes:Record<string,string>={account:'账号',token:'Key',channel:'当前候选'};
export default function RouteHealth({route,onReset}:{route:Route;onReset?:()=>void}){
 const[protocol,setProtocol]=useState('chat');const{message,modal}=App.useApp();const client=useQueryClient();
 const q=useQuery({queryKey:['route-health',route.id,route.version,protocol],queryFn:()=>api<RouteHealthResult>('/routes/'+route.id+'/health?protocol='+protocol),refetchInterval:15000});
 const reset=useMutation({mutationFn:({candidate,cooldown}:{candidate:GatewayCandidate;cooldown:GatewayCooldown})=>api('/routes/'+route.id+'/cooldown-reset',{method:'POST',body:JSON.stringify({version:q.data!.decision.routeVersion,channelId:candidate.channel.id,cooldown})}),onSuccess:()=>{message.success('已解除所选冷却；其他权限与限制仍生效');client.invalidateQueries({queryKey:['route-health']});onReset?.();},onError:e=>{message.error(e.message);client.invalidateQueries({queryKey:['route-health']});}});
 const confirm=(candidate:GatewayCandidate,cooldown:GatewayCooldown)=>{const type=cooldown.scope.split(':')[0];modal.confirm({title:'解除'+scopes[type]+'冷却？',content:<Space orientation="vertical"><span>{reasonText(cooldown.reason)} · 原到期时间 {new Date(cooldown.until).toLocaleString()}</span><span>{type==='account'?'会影响所有路由中使用此账号的Key。':type==='token'?'会影响所有路由中使用此Key的候选。':'只影响这条候选。'}解除后下次请求可以重新竞争，可能再次失败；历史评分、配额和账单采集限流保持原样。本操作会记录审计。</span></Space>,okText:'解除冷却',onOk:()=>reset.mutateAsync({candidate,cooldown})});};
 return <Card style={{marginTop:20}} title="候选健康与恢复" extra={<Space><Select aria-label="健康统计协议" value={protocol} options={protocolOptions} onChange={setProtocol}/><Button loading={q.isFetching} onClick={()=>q.refetch()}>刷新状态</Button></Space>}>
  <Alert type="info" showIcon title="冷却到期不等于已验证恢复" description="按所选协议查看最近100次完成尝试中的有效样本。冷却到期只结束冷却：该 Key 开启真实探测时会进入「冷却已结束，等待恢复探测」，需按计划完成一次恢复验证并通过后才重新参与选路；未开启时冷却到期即可再次竞争。手动解除冷却只清除冷却记录，不会跳过恢复复测，也不代表已验证恢复。此处是来源健康与基础资格，不含具体分发Key授权和额度；请在选路预演核对实际可用性。刷新只读取本地，不调用模型。"/>
  {q.error&&<Alert type="error" title={q.error.message}/>}
  <Table<GatewayCandidate> style={{marginTop:16}} size="small" rowKey={v=>v.channel.id!} loading={q.isPending} dataSource={q.data?.decision.candidates||[]} pagination={false} scroll={{x:1050}} columns={[
   {title:'站点 / 账号 / Key',render:(_,v)=><><strong>{v.channel.siteName} / {v.channel.accountName}</strong><div className="muted">{v.channel.tokenName} · {v.channel.upstreamModel}</div></>},
   {title:'基础资格',render:(_,v)=><><Tag color={v.eligible?'green':'default'}>{v.eligible?'基础合格':'排除'}</Tag><span>{reasonText(v.reason)}</span></>},
   {title:'平滑成功率 / 样本',render:(_,v)=><>{(v.successRate*100).toFixed(1)}% / {v.samples}<div className="muted">冷启动先验19/20</div></>},
   {title:'首响应 / 当前Key负载',render:(_,v)=><>{v.averageTtftMs?Math.round(v.averageTtftMs)+' ms':'无样本'} / {v.inflight}</>},
   {title:'当前冷却（独立解除）',render:(_,v)=>(v.cooldowns||[]).length?<Space orientation="vertical">{v.cooldowns!.map(c=><div key={c.scope}><Tag color="orange">{scopes[c.scope.split(':')[0]]||c.scope}</Tag>{reasonText(c.reason)}<div className="muted">至 {new Date(c.until).toLocaleString()} <Tooltip title="手动解除只清除冷却记录，不会跳过恢复复测；恢复仍需按计划验证通过"><Button size="small" type="link" loading={reset.isPending} onClick={()=>confirm(v,c)}>解除此项</Button></Tooltip></div></div>)}</Space>:<span className="muted">无活动冷却</span>}
  ]}/>
  <details style={{marginTop:16}}><summary>最近20次人工解除记录</summary>{q.data?.resets.length?<Table rowKey="id" size="small" pagination={false} dataSource={q.data.resets} scroll={{x:650}} columns={[{title:'操作时间',dataIndex:'resetAt',render:(v:string)=>new Date(v).toLocaleString()},{title:'范围',dataIndex:'scope',render:(v:string)=><Typography.Text>{(scopes[v.split(':')[0]]||v)+' #'+v.split(':')[1]}</Typography.Text>},{title:'原原因',dataIndex:'reason',render:reasonText},{title:'原到期',dataIndex:'until',render:(v:string)=>new Date(v).toLocaleString()}]}/>:<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无人工解除记录"/>}</details>
 </Card>;
}
