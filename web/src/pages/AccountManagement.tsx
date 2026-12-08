import { Alert, App, Button, Card, Descriptions, Form, Input, InputNumber, Space, Switch, Table, Tag, Typography } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Account, type Site } from '../api';
import SessionSettings from './SessionSettings';
import {limitText} from '../limits';
import { formatTime } from '../time';

type Group = { id:number;name:string;platform:string;status:string;subscriptionType:string;rate:number|null;userRate:number|null;peakEnabled:boolean;peakStart:string;peakEnd:string;peakRate:number|null;rpmLimit:number|null };
type UpstreamKey = {id:number;name:string;groupId:number|null;status:string;quota:number|null;quotaUsed:number|null;expiresAt:string;localTokenId:number;ipWhitelist:string[];ipBlacklist:string[];rateLimit5h:number|null;rateLimit1d:number|null;rateLimit7d:number|null};
type Settings = {autoSync:boolean;intervalMinutes:number;notes:string};
type State = {settings:Settings;lastAttemptAt:string;lastError:string;snapshot:null|{source:string;syncedAt:string;profile:{id:number;username:string;balance:number|null;frozenBalance:number|null;concurrency:number|null;rpmLimit:number|null;status:string};usage:{timezone:string;todayActualCost:number|null;totalActualCost:number|null;todayOriginalCost:number|null;totalOriginalCost:number|null;todayRequests:number|null;totalRequests:number|null};groups:Group[];keys:UpstreamKey[]}};
const value = (n:unknown) => n === null || n === undefined ? '未提供' : String(n);
export default function AccountManagement({account,site}:{account:Account;site:Site}) {
 const client=useQueryClient();const{message}=App.useApp();const[form]=Form.useForm();
 const q=useQuery({queryKey:['account-management',account.id],queryFn:()=>api<State>(`/accounts/${account.id}/management`)});
 const refresh=(data:State)=>{client.setQueryData(['account-management',account.id],data);for(const queryKey of [['sites'],['accounts'],['site-keys'],['account-tokens']])client.invalidateQueries({queryKey});};
 const sync=useMutation({mutationFn:()=>api<State>(`/accounts/${account.id}/sync`,{method:'POST'}),onSuccess:data=>{refresh(data);message.success('账号、消费、分组与 Key 数据已同步');},onError:e=>{message.error(e.message);q.refetch();}});
 const [credentialForm]=Form.useForm();
 const rotate=useMutation({mutationFn:(v:{accessToken:string})=>api(`/accounts/${account.id}`,{method:'PUT',body:JSON.stringify({name:account.name,accessToken:v.accessToken})}),onSuccess:()=>{credentialForm.resetFields();q.refetch();client.invalidateQueries({queryKey:['account-session',account.id]});for(const queryKey of [['accounts']])client.invalidateQueries({queryKey});message.success('管理凭证已换绑；旧补账已隔离，请重新同步并核验 Key 计费');},onError:e=>message.error(e.message)});
 const save=useMutation({mutationFn:(v:Settings)=>api<State>(`/accounts/${account.id}/management`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:data=>{refresh(data);message.success('本地同步设置已保存');},onError:e=>message.error(e.message)});
 const s=q.data?.snapshot;
 return <Space orientation="vertical" size={18} style={{width:'100%'}}>
  <Alert type="info" showIcon title="上游数据与本地设置分开管理" description="同步读取用户身份、余额/冻结余额、消费汇总、分组/个人倍率、高峰规则及 Key 限额。不会修改上游权限、覆盖本地模型禁用名单或将分组基础倍率冒充最终有效倍率。自动导入的新 Key 默认启用并安排模型目录维护与基础探测；通过探测后才进入自动路由，已手动停用的 Key 不会因同步恢复。"/>
  {site.platform!=='sub2api'&&<Alert type="warning" title="当前自动管理同步仅适配 Sub2API；New API 管理同步尚未实现。"/>}
  {site.platform==='sub2api'&&<SessionSettings accountId={account.id}/>}
  <Space wrap><Button type="primary" loading={sync.isPending} disabled={site.platform!=='sub2api'||!site.enabled||!account.enabled||!account.hasManagementToken} onClick={()=>sync.mutate()}>立即同步上游数据</Button><span>最后成功：{s?.syncedAt?formatTime(s.syncedAt):'尚未同步'}</span><span>最近尝试：{q.data?.lastAttemptAt?formatTime(q.data.lastAttemptAt):'—'}</span></Space>
  {q.error&&<Alert type="error" title={q.error.message}/>}{q.data?.lastError&&<Alert type="warning" title="最近同步失败，当前展示的是上次成功数据" description={q.data.lastError}/>}
  <Card size="small" title="管理凭证轮换"><Form form={credentialForm} layout="inline" onFinish={v=>rotate.mutate(v)}><Form.Item name="accessToken" rules={[{required:true,message:'请输入新管理凭证'}]}><Input.Password placeholder="新的管理 Access Token" autoComplete="new-password" style={{width:320}}/></Form.Item><Button htmlType="submit" loading={rotate.isPending}>更新凭证</Button></Form><Typography.Text type="secondary">手工更换凭证按账号换绑处理：旧 Key 编号、同步快照与计费核验失效，未完成补账隔离，已匹配账单保留。请重新同步并核验计费；调用密钥正文保留。托管自动续期保持原归属。</Typography.Text></Card>
  {q.data&&<Card size="small" title="本地同步设置"><Form form={form} key={account.id} layout="vertical" initialValues={q.data.settings} onFinish={v=>save.mutate(v)}>
    <div className="form-two"><Form.Item name="autoSync" label="后台定时同步" valuePropName="checked"><Switch disabled={site.platform!=='sub2api'}/></Form.Item><Form.Item name="intervalMinutes" label="同步间隔（分钟，5–1440）" rules={[{required:true}]}><InputNumber min={5} max={1440} precision={0}/></Form.Item></div><Form.Item name="notes" label="本地备注"><Input.TextArea rows={2} maxLength={600}/></Form.Item><Button htmlType="submit" loading={save.isPending}>保存同步设置</Button>
  </Form></Card>}
  {s&&<>
   <Card size="small" title="上游用户与消费快照（只读）"><Descriptions size="small" column={3} items={[
    {key:'id',label:'上游用户',children:`${s.profile.username} (#${s.profile.id})`},{key:'status',label:'状态',children:s.profile.status},{key:'balance',label:'余额 USD',children:value(s.profile.balance)},{key:'frozen',label:'冻结余额 USD',children:value(s.profile.frozenBalance)},{key:'concurrency',label:'上游用户并发',children:limitText(s.profile.concurrency)},{key:'rpm',label:'上游 RPM',children:limitText(s.profile.rpmLimit)},
    {key:'today',label:'今日实际消费 USD',children:value(s.usage.todayActualCost)},{key:'total',label:'累计实际消费 USD',children:value(s.usage.totalActualCost)},{key:'original',label:'今日原始费用 USD',children:value(s.usage.todayOriginalCost)},{key:'requests',label:'今日请求',children:value(s.usage.todayRequests)},{key:'totalrequests',label:'累计请求',children:value(s.usage.totalRequests)},{key:'tz',label:'统计时区',children:s.usage.timezone},
   ]}/></Card>
   <Card size="small" title="可用分组与倍率（上游只读）"><Table<Group> rowKey="id" size="small" dataSource={s.groups} scroll={{x:800}} columns={[
    {title:'分组',render:(_,g)=><>{g.name}<div className="muted">#{g.id} · {g.platform}</div></>},{title:'状态',dataIndex:'status'},{title:'计费类型',dataIndex:'subscriptionType'},{title:'基础倍率',render:(_,g)=>value(g.rate)},{title:'个人覆盖倍率',render:(_,g)=>value(g.userRate)},{title:'高峰规则',render:(_,g)=>g.peakEnabled?`${g.peakStart}–${g.peakEnd} ×${value(g.peakRate)}`:'未开启'},{title:'RPM',render:(_,g)=>limitText(g.rpmLimit)},
   ]}/></Card>
   <Card size="small" title="上游 Key 参数（只读，密钥不回显）"><Table<UpstreamKey> rowKey="id" size="small" dataSource={s.keys} scroll={{x:1000}} columns={[
    {title:'Key',render:(_,k)=><>{k.name}<div className="muted">上游 #{k.id} · 本地 #{k.localTokenId||'未绑定'}</div></>},{title:'分组',render:(_,k)=>value(k.groupId)},{title:'状态',render:(_,k)=><Tag>{k.status}</Tag>},{title:'额度 / 已用 USD',render:(_,k)=>`${limitText(k.quota)} / ${value(k.quotaUsed)}`},{title:'过期时间',render:(_,k)=>k.expiresAt?formatTime(k.expiresAt):'未设置'},{title:'5h / 1d / 7d 金额限额',render:(_,k)=>[k.rateLimit5h,k.rateLimit1d,k.rateLimit7d].map(limitText).join(' / ')},{title:'IP 白名单',render:(_,k)=>k.ipWhitelist?.join(', ')||'未设置'},{title:'IP 黑名单',render:(_,k)=>k.ipBlacklist?.join(', ')||'未设置'},
   ]}/><Alert type="info" title="上游并发、RPM、额度与窗口限额的 0 表示无限制；未提供表示上游未返回，不等同于无限制。此处不自动修改计费确认与本地并发限制。"/></Card>
  </>}
 </Space>;
}
