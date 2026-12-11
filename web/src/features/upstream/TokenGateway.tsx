import {useEffect,useState} from 'react';
import {Alert,App,Button,Card,Form,Input,InputNumber,Select,Space,Typography} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,type AccountToken,type TokenGatewaySettings} from '../../api';
import {formatTime,inputTime,toApiTime} from '../../time';
export default function TokenGateway({token}:{token:AccountToken}){
 const[form]=Form.useForm();const[upstreamId,setUpstreamId]=useState<number|null>(token.upstreamId>0?token.upstreamId:null);const{message}=App.useApp();const client=useQueryClient();
 // Opening another Key must prefill its own upstream id, not the previously
 // inspected one; the state initializer alone only covers the first mount.
 useEffect(()=>{setUpstreamId(token.upstreamId>0?token.upstreamId:null)},[token.id,token.upstreamId]);
 const q=useQuery({queryKey:['token-gateway',token.id],queryFn:()=>api<TokenGatewaySettings>('/tokens/'+token.id+'/gateway')});
 // 表单回显给人看的是 `2027-01-01 00:00:00`（按业务时区解释），接口返回的 RFC3339 只在这里转换。
 const shown=(v:TokenGatewaySettings)=>({...v,validUntil:inputTime(v.validUntil)});
 const refresh=(v:TokenGatewaySettings)=>{client.setQueryData(['token-gateway',token.id],v);client.invalidateQueries({queryKey:['model-pools']});form.setFieldsValue(shown(v));message.success('计费信息已保存');};
 // 提交前把人工填写的时间规整成 RFC3339；格式不对就抛错，由 onError 就地提示并阻止保存。
 const save=useMutation({mutationFn:(v:TokenGatewaySettings)=>api<TokenGatewaySettings>('/tokens/'+token.id+'/gateway',{method:'PUT',body:JSON.stringify({...v,validUntil:toApiTime(v.validUntil),billingSource:'manual'})}),onSuccess:refresh,onError:e=>message.error(e.message)});
 const inspect=useMutation({mutationFn:()=>api<TokenGatewaySettings>('/tokens/'+token.id+'/inspect-billing',{method:'POST',body:JSON.stringify({upstreamId})}),onSuccess:refresh,onError:e=>message.error(e.message)});
 return <Space orientation="vertical" size={20} style={{width:'100%'}}><Alert type="info" showIcon title="计费按此 Key 的分组判断" description="余额 Key 才能参与首版调度。订阅或未知会被排除；同一账号的其他余额 Key 可继续使用。实际倍率用于筛选，费用使用路由中配置的最终单价，避免重复乘倍率。"/>
 <Card title="Sub2API 自动核验"><Typography.Paragraph type="secondary">填写站点中的 Key 编号，使用本账号管理凭证核对完整 Key 身份和分组；身份无法验证时不更新。New API 暂用下方人工确认。</Typography.Paragraph><Space><InputNumber min={1} precision={0} value={upstreamId} onChange={setUpstreamId} placeholder="上游 Key 编号"/><Button loading={inspect.isPending} disabled={!upstreamId} onClick={()=>inspect.mutate()}>核验此 Key</Button></Space></Card>
 {q.error&&<Alert type="error" title={q.error.message}/>}
 {q.data&&<Form form={form} key={token.id} layout="vertical" initialValues={shown(q.data)} onFinish={v=>save.mutate(v)}>
  <Typography.Paragraph type="secondary">倍率窗口的判定依据：24 小时内的日志倍率 {q.data.logRate??'暂无'}{q.data.logRateAt?`（上游调用于 ${formatTime(q.data.logRateAt)}）`:''} → 快照倍率 {q.data.snapshotRate??'未知'} → 实际倍率 {q.data.effectiveRate??'未知'}。人工保存只写实际倍率，不会改动日志倍率与快照倍率。</Typography.Paragraph>
 <Typography.Paragraph>当前来源：<strong>{q.data.billingSource}</strong>；有效期：{q.data.validUntil?formatTime(q.data.validUntil):'尚未确认'}</Typography.Paragraph>
 <Form.Item name="billingMode" label="计费类型" rules={[{required:true}]}><Select options={[{value:'unknown',label:'未知（不参与）'},{value:'balance',label:'余额消耗'},{value:'subscription',label:'订阅（仅预留，不参与）'}]}/></Form.Item>
 <Form.Item name="groupId" label="上游分组编号"><Input/></Form.Item>
 <div className="form-two"><Form.Item name="groupRate" label="分组基础倍率"><InputNumber min={0} max={100000}/></Form.Item><Form.Item name="effectiveRate" label="实际有效倍率（含个人/时段修正）"><InputNumber min={0} max={100000}/></Form.Item></div>
 <Form.Item name="validUntil" label="核验有效期（未来 30 天内，含时区）" rules={[{required:true}]}><Input placeholder={inputTime(Date.now()+86400000)}/></Form.Item>
 <div className="form-two"><Form.Item name="maxAccountInflight" label="整个账号并发上限" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={1000} precision={0}/></Form.Item><Form.Item name="maxKeyInflight" label="此 Key 并发上限" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={1000} precision={0}/></Form.Item></div>
 <Alert type="info" showIcon title="并发限制独立生效" description="账号上限与此 Key 上限同时生效。相同账号各 Key 声明的账号上限取最小正数，0 不增加限制，全部为 0 时账号无限制；尚未配置时默认 0（无限制）。"/>
 <Alert type="warning" title="人工确认会标记为 manual" description="高峰倍率可能变化，短有效期更适合动态分组。"/>
 <Button type="primary" htmlType="submit" loading={save.isPending} style={{marginTop:16}}>保存人工确认</Button></Form>}</Space>;
}
