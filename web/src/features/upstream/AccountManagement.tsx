import { Alert, App, Button, Card, Descriptions, Form, Input, InputNumber, Popconfirm, Space, Table, Tag, Tooltip, Typography } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Account, type Site } from '../../api';
import SessionSettings from './SessionSettings';
import { refreshTokenHelp } from '../../credential-help';
import {limitText} from '../../limits';
import { formatTime } from '../../time';

type Group = { id:number;name:string;platform:string;status:string;subscriptionType:string;rate:number|null;userRate:number|null;peakEnabled:boolean;peakStart:string;peakEnd:string;peakRate:number|null;rpmLimit:number|null };
type UpstreamKey = {id:number;name:string;groupId:number|null;status:string;quota:number|null;quotaUsed:number|null;expiresAt:string;localTokenId:number;ipWhitelist:string[];ipBlacklist:string[];rateLimit5h:number|null;rateLimit1d:number|null;rateLimit7d:number|null};
// 自动同步始终开启（没有开关）：没有上游快照就取不到余额、Key 状态与分组倍率，
// 网关也就无法判断一把 Key 能不能选路。操作员能调的只有间隔。
type Settings = {intervalMinutes:number;notes:string};
type State = {settings:Settings;lastAttemptAt:string;lastError:string;snapshot:null|{source:string;syncedAt:string;profile:{id:number;username:string;balance:number|null;frozenBalance:number|null;concurrency:number|null;rpmLimit:number|null;status:string};usage:{timezone:string;todayActualCost:number|null;totalActualCost:number|null;todayOriginalCost:number|null;totalOriginalCost:number|null;todayRequests:number|null;totalRequests:number|null};groups:Group[];keys:UpstreamKey[]}};
// 凭证是一整套：Access Token 与 Refresh Token 一起填写、一次提交。接口回报 Refresh Token
// 的去向（stored 已保存 / cleared 已清除 / unchanged 未改动），页面据此说明续期是否还在。
type CredentialSet = {accessToken:string;refreshToken?:string};
type CredentialResult = {ok:boolean;refreshToken?:'stored'|'cleared'|'unchanged'};
const value = (n:unknown) => n === null || n === undefined ? '未提供' : String(n);
export default function AccountManagement({account,site}:{account:Account;site:Site}) {
  const client=useQueryClient();const{message}=App.useApp();const[form]=Form.useForm();const[credentialForm]=Form.useForm<CredentialSet>();
  const sub2api=site.platform==='sub2api';
  const q=useQuery({queryKey:['account-management',account.id],queryFn:()=>api<State>(`/accounts/${account.id}/management`)});
  const refresh=(data:State)=>{client.setQueryData(['account-management',account.id],data);for(const queryKey of [['sites'],['accounts'],['site-keys'],['account-tokens']])client.invalidateQueries({queryKey});};
  const sync=useMutation({mutationFn:()=>api<State>(`/accounts/${account.id}/sync`,{method:'POST'}),onSuccess:data=>{refresh(data);message.success('账号、消费、分组与 Key 数据已同步');},onError:e=>{message.error(e.message);q.refetch();}});
  const rotate=useMutation({
    mutationFn:(v:CredentialSet)=>api<CredentialResult>(`/accounts/${account.id}`,{method:'PUT',body:JSON.stringify({name:account.name,accessToken:v.accessToken.trim(),refreshToken:v.refreshToken?.trim()||undefined})}),
    onSuccess:result=>{
      credentialForm.resetFields();q.refetch();client.invalidateQueries({queryKey:['account-session',account.id]});for(const queryKey of [['accounts']])client.invalidateQueries({queryKey});
      if(!sub2api)message.success('管理凭证已更新；请重新同步并核验 Key 计费');
      else if(result.refreshToken==='stored')message.success('整套凭证已更新：Access Token 与 Refresh Token 已保存，托管续期继续；请重新同步并核验 Key 计费');
      else if(result.refreshToken==='unchanged')message.info('Access Token 与已保存的一致，没有改动');
      else message.warning('Access Token 已更新；未填 Refresh Token，旧 Refresh Token 已清除，托管续期已停用；请重新同步并核验 Key 计费',8);
    },
    onError:e=>message.error(e.message)});
  const save=useMutation({mutationFn:(v:Settings)=>api<State>(`/accounts/${account.id}/management`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:data=>{refresh(data);message.success('本地同步设置已保存');},onError:e=>message.error(e.message)});
  const s=q.data?.snapshot;
  const newAccess=Form.useWatch('accessToken',credentialForm)??'';
  const newRefresh=Form.useWatch('refreshToken',credentialForm)??'';
  // 凭证是一整套：只填 Access Token 就提交会清掉旧 Refresh Token，提交前必须让操作员确认。
  const dropsRenewal=sub2api&&!!newAccess.trim()&&!newRefresh.trim();
  // 同步按钮不可用时要说清原因，而不是只给一个点不动的按钮。
  const syncBlocked=!sub2api?'当前自动管理同步仅适配 Sub2API；New API 管理同步尚未实现':!site.enabled?'站点已停用，启用后才能同步':!account.enabled?'账号已停用，启用后才能同步':!account.hasManagementToken?'尚未配置管理凭证':'';
  return <Space orientation="vertical" size={16} style={{width:'100%'}}>
   <div className="account-sync-head">
    <div className="account-sync-head-main">
     <Space wrap size={8}><strong>{account.name}</strong><Tag>{site.name}</Tag><Tag color={sub2api?'purple':'blue'}>{sub2api?'Sub2API':'New API'}</Tag><Tag color={account.enabled?'green':'default'}>{account.enabled?'已启用':'已停用'}</Tag><Tag color={account.hasManagementToken?'green':'default'}>{account.hasManagementToken?'管理凭证已配置':'管理凭证未配置'}</Tag></Space>
     <div className="muted">最后成功同步：{s?.syncedAt?formatTime(s.syncedAt):'尚未同步'} · 最近尝试：{q.data?.lastAttemptAt?formatTime(q.data.lastAttemptAt):'—'}</div>
    </div>
    <Tooltip title={syncBlocked||'读取用户身份、余额/冻结余额、消费汇总、分组/个人倍率、高峰规则及 Key 限额'}><span><Button type="primary" loading={sync.isPending} disabled={!!syncBlocked} onClick={()=>sync.mutate()}>立即同步上游数据</Button></span></Tooltip>
   </div>
   {site.platform!=='sub2api'&&<Alert type="warning" showIcon title="当前自动管理同步仅适配 Sub2API；New API 管理同步尚未实现。"/>}
   {q.error&&<Alert type="error" title={q.error.message}/>}{q.data?.lastError&&<Alert type="warning" showIcon title="最近同步失败，当前展示的是上次成功数据" description={q.data.lastError}/>}
   <Alert type="info" showIcon title="上游数据与本地设置分开管理" description="同步读取用户身份、余额/冻结余额、消费汇总、分组/个人倍率、高峰规则及 Key 限额。不会修改上游权限、覆盖本地模型禁用名单或将分组基础倍率冒充最终有效倍率。自动导入的新 Key 默认启用并安排模型目录维护与基础探测；通过探测后才进入自动路由，已手动停用的 Key 不会因同步恢复。"/>
   <Card size="small" title="管理凭证 · 整套更新">
    <Alert type="info" showIcon style={{marginBottom:12}} title="上游签发的是一整套凭证：Access Token + Refresh Token" description={sub2api?'重新登录后两者一起拿到，请一起粘贴、一次提交。只换 Access Token 会清掉旧 Refresh Token，托管续期随之失效；Access Token 不变时也可以只在这里补录新的 Refresh Token。':'该平台没有托管续期，只更新 Access Token。'}/>
    <Form form={credentialForm} className="account-credential-form" layout="vertical" onFinish={v=>rotate.mutate(v)} disabled={rotate.isPending}>
     <div className={sub2api?'form-two':undefined}>
      <Form.Item name="accessToken" label="管理 Access Token" rules={[{required:true,message:'请输入新的管理 Access Token'},{max:8192}]} extra="上游用户登录 Session 的 Access Token，不是 sk- 开头的调用 Key。"><Input.Password placeholder="新的管理 Access Token" autoComplete="new-password"/></Form.Item>
      {sub2api&&<Form.Item name="refreshToken" label="配套 Refresh Token（建议一起填写）" rules={[{max:8192}]} extra={refreshTokenHelp}><Input.Password placeholder="与新 Access Token 配套的 refresh_token" autoComplete="new-password"/></Form.Item>}
     </div>
     {sub2api
      ?<Popconfirm title="只更新 Access Token？" description="未填 Refresh Token：旧 Refresh Token 会被清除，托管续期随之失效。" okText="仍然只更新 Access Token" cancelText="去补填" disabled={!dropsRenewal} onConfirm={()=>credentialForm.submit()}><Button type="primary" htmlType={dropsRenewal?'button':'submit'} loading={rotate.isPending}>更新整套凭证</Button></Popconfirm>
      :<Button type="primary" htmlType="submit" loading={rotate.isPending}>更新凭证</Button>}
    </Form>
    <Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.7,marginTop:10,marginBottom:0}}>验证为同一上游用户时按续期处理：同步快照、Key 编号与计费核验保留，托管续期保持原归属。无法验证时按换绑处理：旧 Key 编号、同步快照与计费核验失效，未完成补账隔离，已匹配账单保留。无论哪种都请重新同步并核验计费；调用密钥正文保留。</Typography.Paragraph>
   </Card>
   {site.platform==='sub2api'&&<SessionSettings accountId={account.id}/>}
   {q.data&&<Card size="small" title="自动同步设置"><Alert type="info" showIcon style={{marginBottom:12}} title="自动同步始终开启" description="账号、Key 与余额必须由上游同步获得，所以这里没有「开启/关闭自动同步」的开关。同步按下面的间隔在后台进行，并额外加最多 5 分钟抖动，避免同一站点的多个账号同时打上游。"/><Form form={form} key={account.id} layout="vertical" initialValues={q.data.settings} onFinish={v=>save.mutate(v)}>
     <div className="form-two"><Form.Item name="intervalMinutes" label="同步间隔（分钟，5–1440）" rules={[{required:true}]} extra="默认 15 分钟；实际到期时间 = 间隔 + 0–5 分钟抖动"><InputNumber min={5} max={1440} precision={0}/></Form.Item></div><Form.Item name="notes" label="本地备注"><Input.TextArea rows={2} maxLength={600}/></Form.Item><Button htmlType="submit" loading={save.isPending}>保存同步设置</Button>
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
