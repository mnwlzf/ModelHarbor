import { useEffect, useRef, useState } from 'react';
import { Alert, App, Button, Card, Checkbox, Col, Form, Input, InputNumber, Modal, Row, Select, Space, Switch, Typography } from 'antd';
import { ArrowDownOutlined, ArrowUpOutlined, DeleteOutlined, PlusOutlined, ThunderboltOutlined } from '@ant-design/icons';
import { useMutation } from '@tanstack/react-query';
import { api, type Site, type SiteOptions } from '../../api';

type Values = Omit<SiteOptions, 'paramOverride'> & { name:string; baseUrl:string; platform:string; paramOverrideText:string };
const browserUA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Safari/537.36';

// Layout follows Metapi's site editor: single column, one card per concern.
export default function SiteEditor({ site, onClose, onSaved }: { site?:Site; onClose:()=>void; onSaved:(id:number)=>void }) {
 const [form] = Form.useForm<Values>(); const { message } = App.useApp();
 const [detecting,setDetecting]=useState(false);
 const [detectNote,setDetectNote]=useState('');
 const [detectFailed,setDetectFailed]=useState(false);
 const lastDetected=useRef('');
 const base = Form.useWatch('baseUrl',form) ?? '';
 const platform = Form.useWatch('platform',form);
 const headers = Form.useWatch('customHeaders',form) ?? [];
 const override = Form.useWatch('customHeadersOverrideRequestHeaders',form);
 const browser = headers.some(h=>h.key?.toLowerCase()==='user-agent'&&h.value===browserUA)&&override;
 useEffect(()=>{ form.setFieldsValue({name:site?.name??'',baseUrl:site?.baseUrl??'',platform:site?.platform??undefined,proxyUrl:site?.proxyUrl??'',globalWeight:site?.globalWeight??1,apiEndpoints:site?.apiEndpoints??[],customHeaders:site?.customHeaders??[],customHeadersOverrideRequestHeaders:site?.customHeadersOverrideRequestHeaders??false,autoProbeDefault:site?.autoProbeDefault??true,paramOverrideText:site?.paramOverride?JSON.stringify(site.paramOverride,null,2):''}); },[form,site]);

 const detect = async (silent:boolean) => {
  const url=(form.getFieldValue('baseUrl')??'').trim();
  if(!url){ if(!silent) message.warning('请先填写主站点 URL'); return; }
  if(lastDetected.current===url && silent) return;
  setDetecting(true); setDetectFailed(false);
  try{
   const result=await api<{platform:string;detail:string}>('/sites/detect',{method:'POST',body:JSON.stringify({baseUrl:url,proxyUrl:form.getFieldValue('proxyUrl')??'',customHeaders:(form.getFieldValue('customHeaders')??[]).filter((h:{key:string})=>h.key?.trim()),customHeadersOverrideRequestHeaders:form.getFieldValue('customHeadersOverrideRequestHeaders')??false})});
   lastDetected.current=url;
   if(result.platform==='sub2api'||result.platform==='new-api'){
    form.setFieldValue('platform',result.platform);
    setDetectNote(`已识别为 ${result.platform==='sub2api'?'Sub2API':'New API'}，可手动更改`);
    setDetectFailed(false);
    if(!silent) message.success('已识别平台：'+(result.platform==='sub2api'?'Sub2API':'New API'));
   } else {
    setDetectNote(result.detail||'未能识别平台，请手动选择');
    setDetectFailed(true);
    if(!silent) message.info('未能自动识别平台，请手动选择');
   }
  }catch(e){
   setDetectNote((e as Error).message); setDetectFailed(true);
   if(!silent) message.error((e as Error).message);
  }finally{ setDetecting(false); }
 };

 const save=useMutation({mutationFn:async(v:Values)=>{
  let paramOverride:Record<string,unknown>|null=null;
  if(v.paramOverrideText.trim())paramOverride=JSON.parse(v.paramOverrideText);
  const {paramOverrideText,...body}=v;
  return api<{id?:number}>(site?`/sites/${site.id}`:'/sites',{method:site?'PUT':'POST',body:JSON.stringify({...body,paramOverride,customHeaders:(body.customHeaders??[]).filter(h=>h.key?.trim()||h.value?.trim()),apiEndpoints:(body.apiEndpoints??[]).filter(e=>e.url?.trim())})});
 },onSuccess:r=>{message.success(site?'站点已更新':'站点已添加');onSaved(site?.id??r.id!);},onError:e=>message.error(e.message)});

 const setBrowser=(enabled:boolean)=>{const kept=headers.filter(h=>h.key?.toLowerCase()!=='user-agent'||(!enabled&&h.value!==browserUA));form.setFieldsValue({customHeaders:enabled?[{key:'User-Agent',value:browserUA},...kept]:kept,customHeadersOverrideRequestHeaders:enabled});};

 return <Modal title={site?'编辑站点':'添加站点'} open width={920} centered onCancel={()=>{if(!save.isPending)onClose();}} onOk={()=>form.submit()} confirmLoading={save.isPending} okText={site?'保存修改':'保存站点'} cancelText="取消" destroyOnHidden styles={{body:{maxHeight:'76vh',overflowY:'auto',padding:'16px 24px'}}}>
  <Form form={form} layout="vertical" onFinish={v=>save.mutate(v)}>
   <Form.Item name="name" label="站点名称" rules={[{required:true,message:'请填写站点名称'},{max:100}]} style={{marginBottom:12}}><Input placeholder="站点名称" size="large"/></Form.Item>
   <Form.Item label="主站点 URL" style={{marginBottom:8}}>
    <Space.Compact block>
     <Form.Item name="baseUrl" noStyle rules={[{required:true,message:'请填写主站点地址'},{type:'url',message:'请输入 HTTP(S) 地址'}]}>
      <Input size="large" disabled={!!site?.accountCount} placeholder="准确主站点 URL（面板/登录地址，如 https://api.example.com）" onBlur={()=>{ if(!site && !platform && base.trim()) void detect(true); }} onChange={()=>{lastDetected.current='';setDetectNote('');}}/>
     </Form.Item>
     <Button size="large" icon={<ThunderboltOutlined />} loading={detecting} disabled={!!site||!base.trim()} onClick={()=>void detect(false)}>自动检测</Button>
    </Space.Compact>
   </Form.Item>
   <Form.Item name="platform" label="平台类型" rules={[{required:true,message:'请选择或自动检测平台类型'}]} style={{marginBottom:8}}>
    <Select size="large" placeholder="平台类型（可自动检测）" disabled={!!site} options={[{value:'sub2api',label:'Sub2API'},{value:'new-api',label:'New API'}]}/>
   </Form.Item>
   <Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.7,marginBottom:detectNote?4:16}}>
    主站点 / 面板 / 登录地址，用于登录、面板接口和管理凭证；不要填 OpenAI/Gemini 请求路径。API 请求地址不同时请填到下方地址池。填入 URL 后失焦会自动检测一次，也可点“自动检测”重试。
   </Typography.Paragraph>
   {detectNote&&<Typography.Paragraph type={detectFailed?'warning':'success'} style={{fontSize:12,lineHeight:1.7,marginBottom:16}}>{detectNote}</Typography.Paragraph>}

   <Card size="small" title="API 请求地址池" style={{marginBottom:14}} extra={<Button size="small" type="primary" ghost icon={<PlusOutlined />} onClick={()=>{const list=form.getFieldValue('apiEndpoints')??[];form.setFieldValue('apiEndpoints',[...list,{url:'',enabled:true}]);}}>添加 API 地址</Button>}>
    <Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.7}}>仅用于代理调用与模型目录读取。不填时跟随主站点 URL；多条地址按列表顺序轮询，全部停用时拒绝调用，不回退主站点。</Typography.Paragraph>
    <Form.List name="apiEndpoints">{(fields,{add,remove,move})=><Space orientation="vertical" style={{width:'100%'}}>{fields.map((field,index)=><div key={field.key} className="site-endpoint-row">
      <Row gutter={8} align="middle"><Col flex="auto"><Form.Item name={[field.name,'url']} style={{marginBottom:6}} rules={[{required:true,message:'请填写地址'},{type:'url',message:'请输入 HTTP(S) 地址'}]}><Input placeholder="API 请求地址（如 https://api.example.com）"/></Form.Item></Col><Col flex="none"><Form.Item name={[field.name,'enabled']} valuePropName="checked" style={{marginBottom:6}}><Checkbox>启用</Checkbox></Form.Item></Col></Row>
      <Space size={12}><Typography.Text type="secondary" style={{fontSize:12}}>顺序 #{index+1}</Typography.Text><Button type="link" size="small" disabled={index===0} onClick={()=>move(index,index-1)}>上移</Button><Button type="link" size="small" disabled={index===fields.length-1} onClick={()=>move(index,index+1)}>下移</Button><Button type="link" size="small" danger onClick={()=>remove(field.name)}>删除</Button></Space>
    </div>)}<Button icon={<PlusOutlined />} onClick={()=>add({url:'',enabled:true})}>添加 API 地址</Button></Space>}</Form.List>
   </Card>

   <Card size="small" title="站点自定义请求头" style={{marginBottom:14}} extra={<Button size="small" type="primary" ghost icon={<PlusOutlined />} onClick={()=>{const list=form.getFieldValue('customHeaders')??[];form.setFieldValue('customHeaders',[...list,{key:'',value:''}]);}}>添加请求头</Button>}>
    <Form.List name="customHeaders">{(fields,{add,remove})=><Space orientation="vertical" style={{width:'100%'}}>{fields.map(field=><div key={field.key} className="site-header-row"><Form.Item name={[field.name,'key']} rules={[{required:true,message:'请填请求头名称'}]}><Input placeholder="Header 名称" aria-label={`请求头 ${field.name+1} 名称`}/></Form.Item><Form.Item name={[field.name,'value']} rules={[{required:true,message:'请填请求头值'}]}><Input placeholder="Header 值" aria-label={`请求头 ${field.name+1} 值`}/></Form.Item><Button danger type="text" icon={<DeleteOutlined/>} aria-label="删除请求头" onClick={()=>remove(field.name)}/></div>)}<Button icon={<PlusOutlined />} onClick={()=>add({key:'',value:''})}>添加请求头</Button></Space>}</Form.List>
    <Checkbox checked={browser} onChange={e=>setBrowser(e.target.checked)} style={{marginTop:12}}>浏览器 UA（用于被 Cloudflare / WAF 拦截的站点）</Checkbox>
    <Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.7,marginTop:8,marginBottom:0}}>按 key/value 逐行填写，留空行自动忽略，同名请求头不可重复。鉴权、Cookie、Host 及连接控制头禁止自定义。</Typography.Paragraph>
   </Card>

   <Card size="small" title="请求体参数覆盖（paramOverride）" style={{marginBottom:14}}>
    <Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.7}}>JSON 对象，转发时合并进上游请求体（顶层字段覆盖客户端传参）。仅允许 temperature、top_p、top_k、frequency_penalty、presence_penalty；留空表示不覆盖。</Typography.Paragraph>
    <Form.Item name="paramOverrideText" style={{marginBottom:0}} rules={[{validator:async(_,text)=>{if(!text?.trim())return;let parsed;try{parsed=JSON.parse(text);}catch{throw new Error('请输入有效 JSON');}if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error('必须填写 JSON 对象');const ranges:Record<string,[number,number]>={temperature:[0,2],top_p:[0,1],top_k:[1,1000],frequency_penalty:[-2,2],presence_penalty:[-2,2]};for(const [key,value] of Object.entries(parsed)){if(!ranges[key])throw new Error(`不允许覆盖 ${key}`);if(key==='top_k'&&!Number.isInteger(value))throw new Error('top_k 必须为整数');if(typeof value!=='number'||!Number.isFinite(value)||value<ranges[key][0]||value>ranges[key][1])throw new Error(`${key} 超出允许范围`);}}}]}><Input.TextArea rows={2} placeholder={'{"temperature": 0, "top_p": 0.8}'} style={{fontFamily:'Consolas,monospace'}}/></Form.Item>
   </Card>

   <Row gutter={16}>
    <Col xs={24} sm={12}><Form.Item name="proxyUrl" label="站点代理（可选）" style={{marginBottom:8}}><Input placeholder="如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080" autoComplete="off"/></Form.Item><Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.6}}>HTTP / SOCKS 代理地址，填写后该站点的出站请求将通过此代理。留空则直连。</Typography.Paragraph></Col>
    <Col xs={24} sm={12}><Form.Item name="globalWeight" label="站点全局权重" rules={[{required:true}]} style={{marginBottom:8}}><InputNumber min={0.01} max={100} step={0.1} style={{width:'100%'}}/></Form.Item><Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.6}}>越大越容易被路由选中。建议 0.5–3，默认 1；参与支持权重的调度策略，不改变费用倍率。</Typography.Paragraph></Col>
   </Row>
   <Row gutter={16}>
    <Col xs={24}><Form.Item name="autoProbeDefault" label="新 Key 默认自动探测" valuePropName="checked" style={{marginBottom:8}}><Switch checkedChildren="开启" unCheckedChildren="关闭"/></Form.Item><Typography.Paragraph type="secondary" style={{fontSize:12,lineHeight:1.6}}>开启后，该站点新建或同步导入的 Key 会自动拉取模型目录并按每日限额探测；关闭则该站点的 Key 需要在「模型池」里手动开启。此开关只影响调度策略，不会让已有探测证据失效；画图/音视频/嵌入等非文本模型始终不探测。</Typography.Paragraph></Col>
   </Row>
   {!!site?.accountCount&&<Alert type="info" showIcon title="已有账号的站点不能直接修改主站点地址与平台，避免管理凭证误发其它来源。" />}
  </Form>
 </Modal>;
}
