import { Alert, App, Button, Card, Descriptions, Form, Input, InputNumber, Popconfirm, Space, Tag, Typography } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../../api';
import { refreshTokenHelp } from '../../credential-help';
import { formatTime } from '../../time';

export type SessionState = {hasRefreshToken:boolean;tokenExpiresAt:number|null;upstreamUserId:number|null;status:string;statusMessage:string;lastRefreshAt?:string;lastRefreshAttemptAt?:string;lastRefreshError?:string;refreshRetryAt?:number|null;refreshFailCount?:number;accessState?:string};
// 空白状态保留原来的中文文案（「尚无记录」），只有值存在时才换成 UTC+8 的绝对时间。
const date=(v?:string|number|null)=>v?formatTime(v):'尚无记录';
export default function SessionSettings({accountId}:{accountId:number}){
 const client=useQueryClient();const{message}=App.useApp();const[form]=Form.useForm();
 const q=useQuery({queryKey:['account-session',accountId],queryFn:()=>api<SessionState>(`/accounts/${accountId}/session`),refetchInterval:30000});
 const update=(state:SessionState)=>{client.setQueryData(['account-session',accountId],state);client.invalidateQueries({queryKey:['account-management',accountId]});};
 const save=useMutation({mutationFn:(v:unknown)=>api<SessionState>(`/accounts/${accountId}/session`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:state=>{update(state);form.resetFields();message.success(state.hasRefreshToken?'续期配置已保存，后台将按状态自动尝试续期':'当前为仅 Access Token 模式；凭证已保留，失效后需手动更新');},onError:e=>message.error(e.message)});
 const refresh=useMutation({mutationFn:()=>api<SessionState>(`/accounts/${accountId}/session/refresh`,{method:'POST'}),onSuccess:state=>{update(state);message.success('Access Token 与 Refresh Token 已安全更新');},onError:e=>{message.warning(e.message,8);q.refetch();}});
 const state=q.data;const busy=save.isPending||refresh.isPending;
 const danger=state?.status==='reauth_required';const warning=state?.status==='refresh_backoff'||!state?.hasRefreshToken;
 return <Card size="small" title="Access / Refresh Token 托管续期" extra={<Button size="small" onClick={()=>q.refetch()} loading={q.isFetching}>刷新状态</Button>}>
  {q.error&&<Alert type="error" title={q.error.message}/>}
  {state&&<>
   <Alert showIcon type={danger?'error':warning?'warning':'info'} title={state.statusMessage||(!state.hasRefreshToken?'仅使用 Access Token，尚未托管续期':'已配置托管续期')} description={state.hasRefreshToken?'后台约每分钟检查。缺少到期时间会尝试首次刷新；已知到期时间会提前 2 分钟刷新。刷新失败按退避重试，不会仅因刷新失败停用仍可用的 Access Token。':'首次只填 Access Token 可以正常添加和使用；程序无法凭空获取 Refresh Token。Access Token 被上游拒绝后需重新登录并更新凭证，也可在下面补录 Refresh Token。'}/>
   <Descriptions size="small" column={2} style={{marginTop:16}} items={[
    {key:'id',label:'绑定上游用户',children:state.upstreamUserId??'未验证'},
    {key:'mode',label:'续期模式',children:<Tag color={state.hasRefreshToken?'green':'default'}>{state.hasRefreshToken?'托管续期':'仅 Access Token'}</Tag>},
    {key:'expiry',label:'Access Token 到期',children:state.tokenExpiresAt?date(state.tokenExpiresAt):state.hasRefreshToken?'未知，等待首次刷新补齐':'未知，不进行自动刷新'},
    {key:'access',label:'最近 Access 状态',children:state.accessState==='usable'?'最近请求可用':state.accessState==='rejected'?'上游已拒绝':'尚未确认（不等于失效）'},
    {key:'last',label:'最近刷新成功',children:date(state.lastRefreshAt)},
    {key:'attempt',label:'最近刷新尝试',children:date(state.lastRefreshAttemptAt)},
    {key:'retry',label:'下次允许重试',children:date(state.refreshRetryAt)},
    {key:'failed',label:'连续刷新失败',children:state.refreshFailCount??0},
   ]}/>
   {state.lastRefreshError&&<Alert type="warning" showIcon title="最近续期未成功" description="请确认 Refresh Token 是否仍有效。旧凭证未被覆盖；如果当前 Access Token 仍可用会继续使用。退避期间不会高频重复请求。" style={{margin:'12px 0'}}/>}
   <Form form={form} layout="vertical" onFinish={v=>save.mutate({refreshToken:v.refreshToken?.trim()||undefined,tokenExpiresAt:v.tokenExpiresAt??undefined})} disabled={busy}>
    <Form.Item name="refreshToken" label={state.hasRefreshToken?'只替换 Refresh Token（Access Token 不变，留空保留已保存的）':'补录 Refresh Token（可选）'} extra={refreshTokenHelp} rules={[{max:8192}]}><Input.Password autoComplete="new-password" placeholder="仅填写新的 refresh_token，不回显已保存值"/></Form.Item>
    <Form.Item name="tokenExpiresAt" label="Access Token 到期时间（可选，毫秒时间戳）" extra="留空保留已有到期时间；首次未填写时会在首次续期成功后自动补齐。"><InputNumber min={1} max={253402300799000} precision={0} style={{width:'100%'}}/></Form.Item>
    <Space wrap><Button htmlType="submit" loading={save.isPending}>保存续期配置</Button><Button loading={refresh.isPending} disabled={!state.hasRefreshToken||busy||state.status==='refresh_backoff'||state.status==='unbound'} onClick={()=>refresh.mutate()}>立即尝试续期</Button>{state.hasRefreshToken&&<Popconfirm title="关闭托管续期？" description="仅删除 Refresh Token，保留当前 Access Token；过期后需要手动更新。" onConfirm={()=>save.mutate({clearRefreshToken:true})}><Button danger disabled={busy}>关闭托管续期</Button></Popconfirm>}</Space>
   </Form>
   <Typography.Paragraph type="secondary" style={{marginTop:12,marginBottom:0}}>保存补录信息会验证当前管理身份，不修改调用 Key。凭证不写入日志或状态响应，消息提示不包含 Token 原文。</Typography.Paragraph>
  </>}
 </Card>;
}
