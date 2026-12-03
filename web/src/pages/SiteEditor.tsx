import { useEffect, useRef, useState } from 'react';
import { Alert, App, Button, Card, Checkbox, Form, Input, InputNumber, Modal, Select, Space, Switch, Typography } from 'antd';
import { ArrowDownOutlined, ArrowUpOutlined, DeleteOutlined, PlusOutlined } from '@ant-design/icons';
import { useMutation } from '@tanstack/react-query';
import { api, type Site, type SiteOptions } from '../api';

type Values = Omit<SiteOptions, 'paramOverride'> & { name:string; baseUrl:string; platform:string; paramOverrideText:string };
const browserUA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Safari/537.36';

// Field order and grouping follow Metapi's site editor; rendering uses Ant Design.
export default function SiteEditor({ site, onClose, onSaved }: { site?:Site; onClose:()=>void; onSaved:(id:number)=>void }) {
 const [form] = Form.useForm<Values>(); const { message } = App.useApp(); const [detecting,setDetecting]=useState(false);
 const base = Form.useWatch('baseUrl',form) ?? '';
 const detectGeneration=useRef(0);
 useEffect(()=>()=>{detectGeneration.current++;},[]);
 const headers = Form.useWatch('customHeaders',form) ?? [];
 const override = Form.useWatch('customHeadersOverrideRequestHeaders',form);
 const browser = headers.some(h=>h.key?.toLowerCase()==='user-agent'&&h.value===browserUA)&&override;
 useEffect(()=>{ form.setFieldsValue({name:site?.name??'',baseUrl:site?.baseUrl??'',platform:site?.platform??undefined,proxyUrl:site?.proxyUrl??'',globalWeight:site?.globalWeight??1,apiEndpoints:site?.apiEndpoints??[],customHeaders:site?.customHeaders??[],customHeadersOverrideRequestHeaders:site?.customHeadersOverrideRequestHeaders??false,paramOverrideText:site?.paramOverride?JSON.stringify(site.paramOverride,null,2):''}); },[form,site]);
 const save=useMutation({mutationFn:async(v:Values)=>{
  let paramOverride:Record<string,unknown>|null=null;
  if(v.paramOverrideText.trim())paramOverride=JSON.parse(v.paramOverrideText);
  const {paramOverrideText,...body}=v;
  return api<{id?:number}>(site?`/sites/${site.id}`:'/sites',{method:site?'PUT':'POST',body:JSON.stringify({...body,paramOverride,customHeaders:(body.customHeaders??[]).filter(h=>h.key?.trim()||h.value?.trim()),apiEndpoints:(body.apiEndpoints??[]).filter(e=>e.url?.trim())})});
 },onSuccess:r=>{message.success(site?'站点已更新':'站点已添加');onSaved(site?.id??r.id!);},onError:e=>message.error(e.message)});
 const detect=async()=>{const generation=++detectGeneration.current;const before=form.getFieldsValue();const signature=JSON.stringify(before);setDetecting(true);try{const result=await api<{platform:string}>('/sites/detect',{method:'POST',body:JSON.stringify({baseUrl:base,proxyUrl:before.proxyUrl??'',customHeaders:before.customHeaders??[],customHeadersOverrideRequestHeaders:before.customHeadersOverrideRequestHeaders??false})});if(generation!==detectGeneration.current||signature!==JSON.stringify(form.getFieldsValue()))return;if(result.platform==='sub2api'||result.platform==='new-api'){form.setFieldValue('platform',result.platform);message.success('已识别平台：'+result.platform);}else message.info('未能确认平台，请手动选择');}catch(e){message.error((e as Error).message);}finally{setDetecting(false);}};
 const setBrowser=(enabled:boolean)=>{const kept=headers.filter(h=>h.key?.toLowerCase()!=='user-agent'||(!enabled&&h.value!==browserUA));form.setFieldsValue({customHeaders:enabled?[{key:'User-Agent',value:browserUA},...kept]:kept,customHeadersOverrideRequestHeaders:enabled});};
 return <Modal title={site?'编辑站点':'添加站点'} open width={920} onCancel={()=>{if(!save.isPending)onClose();}} onOk={()=>form.submit()} confirmLoading={save.isPending} okText={site?'保存修改':'保存站点'} cancelText="取消" destroyOnHidden styles={{body:{maxHeight:'72vh',overflowY:'auto',paddingRight:8}}}>
  <Form form={form} layout="vertical" onFinish={v=>save.mutate(v)}>
   <div className="form-two">
    <Form.Item name="name" label="站点名称" rules={[{required:true,message:'请填写站点名称'},{max:100}]}><Input placeholder="站点名称"/></Form.Item>
    <Form.Item label="主站点 URL" extra="面板 / 登录 / 管理接口地址；API 请求地址不同时填入下方地址池。"><Space.Compact block><Form.Item name="baseUrl" noStyle rules={[{required:true,message:'请填写主站点地址'},{type:'url',message:'请输入 HTTP(S) 地址'}]}><Input disabled={!!site?.accountCount} placeholder="https://panel.example.com"/></Form.Item><Button loading={detecting} disabled={!base.trim()||!!site} onClick={detect}>自动检测</Button></Space.Compact></Form.Item>
   </div>
   <Form.Item name="platform" label="平台类型" rules={[{required:true,message:'请选择或检测平台类型'}]} extra="当前可用适配器：Sub2API、New API。其它平台不伪装成已支持。"><Select placeholder="平台类型（可自动检测）" disabled={!!site} options={[{value:'sub2api',label:'Sub2API'},{value:'new-api',label:'New API'}]}/></Form.Item>
   {!!site?.accountCount&&<Alert type="info" title="已有账号的站点不能直接修改主站点地址，避免管理凭证误发其它来源。" style={{marginBottom:16}}/>}
   <Card size="small" title="API 请求地址池" style={{marginBottom:16}}>
    <Typography.Paragraph type="secondary">仅用于代理调用和模型目录读取；不填时跟随主站点 URL，多条启用地址按顺序轮询，全部禁用时拒绝调用，不回退主站点。</Typography.Paragraph>
    <Form.List name="apiEndpoints">{(fields,{add,remove,move})=><Space orientation="vertical" style={{width:'100%'}}>{fields.map((field,index)=><div key={field.key} className="site-endpoint-row"><Space.Compact block><Form.Item name={[field.name,'url']} style={{flex:1,marginBottom:8}} rules={[{required:true,message:'请填写地址'},{type:'url',message:'请输入 HTTP(S) 地址'}]}><Input placeholder="https://api.example.com"/></Form.Item><Form.Item name={[field.name,'enabled']} valuePropName="checked" style={{margin:'5px 8px'}}><Switch checkedChildren="启用" unCheckedChildren="停用"/></Form.Item></Space.Compact><Space><Typography.Text type="secondary">顺序 #{index+1}</Typography.Text><Button size="small" icon={<ArrowUpOutlined/>} disabled={index===0} onClick={()=>move(index,index-1)}>上移</Button><Button size="small" icon={<ArrowDownOutlined/>} disabled={index===fields.length-1} onClick={()=>move(index,index+1)}>下移</Button><Button size="small" danger icon={<DeleteOutlined/>} onClick={()=>remove(field.name)}>删除</Button></Space></div>)}<Button icon={<PlusOutlined/>} onClick={()=>add({url:'',enabled:true})}>添加 API 地址</Button></Space>}</Form.List>
   </Card>
   <Card size="small" title="站点自定义请求头" style={{marginBottom:16}}>
    <Form.List name="customHeaders">{(fields,{add,remove})=><Space orientation="vertical" style={{width:'100%'}}>{fields.map(field=><div key={field.key} className="site-header-row"><Form.Item name={[field.name,'key']} rules={[{required:true,message:'请填请求头名称'}]}><Input placeholder="Header 名称" aria-label={`请求头 ${field.name+1} 名称`}/></Form.Item><Form.Item name={[field.name,'value']} rules={[{required:true,message:'请填请求头值'}]}><Input placeholder="Header 值" aria-label={`请求头 ${field.name+1} 值`}/></Form.Item><Button danger type="text" icon={<DeleteOutlined/>} aria-label="删除请求头" onClick={()=>remove(field.name)}/></div>)}<Button icon={<PlusOutlined/>} onClick={()=>add({key:'',value:''})}>添加请求头</Button></Space>}</Form.List>
    <Checkbox checked={browser} onChange={e=>setBrowser(e.target.checked)} style={{marginTop:16}}>浏览器 UA（与 Metapi 相同的 User-Agent 预设）</Checkbox>
    <Typography.Paragraph type="secondary">用于需要浏览器 User-Agent 的站点；不能保证绕过 Cloudflare 或 WAF 验证。鉴权、Cookie、Host 及连接控制头禁止自定义。</Typography.Paragraph>
    <Form.Item name="customHeadersOverrideRequestHeaders" valuePropName="checked" style={{marginBottom:0}}><Checkbox>允许覆盖同名的安全出站请求头</Checkbox></Form.Item>
   </Card>
   <Form.Item name="paramOverrideText" label="请求体参数覆盖（paramOverride）" extra="JSON 对象；允许 temperature、top_p、top_k、frequency_penalty、presence_penalty。不允许覆盖模型、stream、输出长度、工具、输入内容等字段。" rules={[{validator:async(_,text)=>{if(!text?.trim())return;let parsed;try{parsed=JSON.parse(text);}catch{throw new Error('请输入有效 JSON');}if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error('必须填写 JSON 对象');const ranges:Record<string,[number,number]>={temperature:[0,2],top_p:[0,1],top_k:[1,1000],frequency_penalty:[-2,2],presence_penalty:[-2,2]};for(const [key,value] of Object.entries(parsed)){if(!ranges[key])throw new Error(`不允许覆盖 ${key}`);if(key==='top_k'&&!Number.isInteger(value))throw new Error('top_k 必须为整数');if(typeof value!=='number'||!Number.isFinite(value)||value<ranges[key][0]||value>ranges[key][1])throw new Error(`${key} 超出允许范围`);}}}]}><Input.TextArea rows={3} placeholder={'{"temperature": 0, "top_p": 0.8}'} style={{fontFamily:'Consolas,monospace'}}/></Form.Item>
   <div className="form-two"><Form.Item name="proxyUrl" label="站点代理（可选）" extra="HTTP / HTTPS / SOCKS5 代理；留空直连，仅影响此站点出站请求。"><Input placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080" autoComplete="off"/></Form.Item><Form.Item name="globalWeight" label="站点全局权重" rules={[{required:true}]} extra="默认 1，建议 0.5–3。参与支持权重的调度策略，不改变费用倍率。"><InputNumber min={0.01} max={100} step={0.1} style={{width:'100%'}}/></Form.Item></div>
  </Form>
 </Modal>;
}
