import { useRef, useState } from 'react';
import { Alert, App, Button, Card, Checkbox, Descriptions, Form, Input, InputNumber, Modal, Space, Typography } from 'antd';
import { useMutation } from '@tanstack/react-query';
import { api, type Site } from '../api';

type Values = {name?:string;accessToken:string;refreshToken?:string;tokenExpiresAt?:number|null;skipModelFetch:boolean};
type Profile = {id:number;username:string;balance:number|null;status:string};

export default function Sub2APIAccountEditor({site,onClose,onSaved}:{site:Site;onClose:()=>void;onSaved:(id:number)=>void}) {
 const [form]=Form.useForm<Values>();const{message}=App.useApp();
 const [verified,setVerified]=useState<{token:string;profile:Profile}|null>(null);
 const [verifyError,setVerifyError]=useState('');const [verifying,setVerifying]=useState(false);const revision=useRef(0);
 const skip=Form.useWatch('skipModelFetch',form)??false;
 const accessToken=Form.useWatch('accessToken',form)??'';
 const refreshToken=Form.useWatch('refreshToken',form)??'';
 const expires=Form.useWatch('tokenExpiresAt',form);
 const valid=!!verified&&verified.token===accessToken.trim();
 const verify=async()=>{
  const accessToken=(form.getFieldValue('accessToken')??'').trim();if(!accessToken)return;
  const current=++revision.current;setVerifying(true);setVerified(null);setVerifyError('');
  try{const profile=await api<Profile>(`/sites/${site.id}/accounts/verify`,{method:'POST',body:JSON.stringify({accessToken})});if(current!==revision.current||accessToken!==(form.getFieldValue('accessToken')??'').trim())return;setVerified({token:accessToken,profile});message.success('Session 凭证验证成功');}
  catch(e){if(current===revision.current)setVerifyError((e as Error).message);}
  finally{if(current===revision.current)setVerifying(false);}
 };
 const connect=useMutation({mutationFn:(v:Values)=>api<{id:number;initialized:boolean;warning?:string;sessionStatus?:string;sessionMessage?:string}>(`/sites/${site.id}/accounts/connect`,{method:'POST',body:JSON.stringify({...v,name:v.name?.trim(),accessToken:v.accessToken.trim(),refreshToken:v.refreshToken?.trim()||undefined,tokenExpiresAt:v.tokenExpiresAt??undefined})}),onSuccess:result=>{if(result.warning)message.warning(result.warning,8);else message.success(result.initialized?'账号已添加并完成上游数据初始化':'账号已添加');if(result.sessionMessage)message.info(result.sessionMessage,8);onSaved(result.id);},onError:e=>message.error(e.message)});
 const submit=(v:Values)=>{if(!valid){message.warning('请先验证 Token 成功后再添加账号');return;}connect.mutate(v);};
 return <Modal title="添加 Sub2API 账号 · Session 连接" open width={860} footer={<Button disabled={connect.isPending} onClick={onClose}>取消</Button>} onCancel={()=>{if(!connect.isPending){revision.current++;onClose();}}} destroyOnHidden styles={{body:{maxHeight:'74vh',overflowY:'auto'}}}>
  <Form form={form} layout="vertical" initialValues={{skipModelFetch:false}} disabled={connect.isPending} onFinish={submit} onValuesChange={changed=>{if('accessToken' in changed){revision.current++;setVerified(null);setVerifyError('');setVerifying(false);}}}>
   <Alert type="info" showIcon title="使用 Sub2API 管理 Access Token 接入" description="参照 Metapi 的 Session 连接：粘贴用户登录后的 Access Token，可选提供 Refresh Token 托管续期。这里不接收调用 API Key，也不使用浏览器 Cookie 或用户名密码登录。"/>
   <Card size="small" style={{margin:'16px 0'}}><strong>{site.name}</strong><Typography.Text type="secondary" style={{display:'block'}}>{site.baseUrl} · Sub2API</Typography.Text></Card>
   <Form.Item name="name" label="连接名称（可选）" dependencies={['skipModelFetch']} rules={[{max:200}]}><Input placeholder="留空使用验证返回的上游用户名" autoComplete="off"/></Form.Item>
   <Form.Item name="accessToken" label="Session Access Token" rules={[{required:true,message:'请填写管理 Access Token'},{max:8192}]}><Input.Password placeholder="粘贴 Sub2API 用户 Access Token（不是 sk- 调用 Key）" autoComplete="new-password"/></Form.Item>
   <Form.Item name="refreshToken" label="Sub2API refresh_token（可选，用于托管自动续期）" extra={<span>可在已登录的上游站点浏览器控制台执行 <Typography.Text code>localStorage.getItem('refresh_token')</Typography.Text> 获取。刷新凭证加密保存，不回显。</span>} rules={[{max:8192}]}><Input.Password placeholder="留空则不托管自动续期" autoComplete="new-password"/></Form.Item>
   <Form.Item name="tokenExpiresAt" label="token_expires_at（可选，毫秒时间戳）" extra="填写 Refresh Token 后，JWT 临近过期或管理请求返回 401 时尝试续期，并保存新凭证。"><InputNumber min={1} max={8640000000000000} precision={0} style={{width:'100%'}} placeholder="例如 1796300000000"/></Form.Item>
   {valid&&<Alert type="success" showIcon title="Session 凭证有效" description={<Descriptions size="small" column={2} items={[{key:'user',label:'用户名',children:verified.profile.username},{key:'id',label:'上游用户 ID',children:verified.profile.id},{key:'balance',label:'余额 USD',children:verified.profile.balance??'未提供'},{key:'status',label:'状态',children:verified.profile.status}]}/>} style={{marginBottom:16}}/>}
   {verifyError&&<Alert type="error" showIcon title="Token 验证失败" description={verifyError} style={{marginBottom:16}}/>}
   <Form.Item name="skipModelFetch" valuePropName="checked"><Checkbox disabled={connect.isPending}>跳过模型目录初始化（仍验证 Session，并导入 Key 与余额资料）</Checkbox></Form.Item>
   {skip&&<Alert type="warning" showIcon title="本次仍验证凭证、同步账号/消费/分组并导入 Key" description="只跳过逐 Key 模型目录读取，后续可在 Key 模型管理中刷新；不会跳过认证，也不会发送模型测试请求。" style={{marginBottom:16}}/>}
   <Alert style={{marginBottom:16}} type={refreshToken.trim()?'info':'warning'} showIcon title={refreshToken.trim()?(expires?'已填写托管续期信息':'未填到期时间：首次自动刷新后补齐'):'首次只填 Access Token：可添加，但尚未托管续期'} description={refreshToken.trim()?'后台每分钟检查，在到期前 2 分钟或请求被拒绝时尝试续期。失败会退避，不会立即停用仍可用的 Access Token。':'Refresh Token 不能由 Access Token 推导。可先添加账号，之后在“同步与设置”补录；Access Token 失效时会提示重新登录更新。'}/>
   <Space><Button loading={verifying} disabled={!accessToken.trim()||connect.isPending} onClick={verify}>验证 Token</Button><Button type="primary" htmlType="submit" loading={connect.isPending} disabled={verifying||!valid}>添加账号并同步初始化</Button></Space>
   <Typography.Paragraph type="secondary" style={{marginTop:16}}>验证只读取用户资料；添加后同步用户、消费、分组及 Key 元数据。不会自动发起真实模型探测，已有 Key 的模型禁用策略保持不变。</Typography.Paragraph>
  </Form>
 </Modal>;
}
