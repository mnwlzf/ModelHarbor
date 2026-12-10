import BillingScopes from './BillingScopes';
import {useState} from 'react';
import {Alert,App,Button,Form,Input,Modal,Select,Space,Table,Tag} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,num,type UpstreamBilling,type BillingSyncAccount} from '../../api';
import {refreshTokenHelp} from '../../credential-help';
import {billingUnmatchableText,billingZeroUsage,rateText,usdPrecise} from '../../consumption';
import {formatTime} from '../../time';
const labels:Record<string,string>={matched:'已按 ID 对账',pending:'待上游入账',paused:'已暂停',expired:'超出回补期限',detached:'已隔离，保留历史',unmatchable:'无法对账',not_queued:'等待排队',not_applicable:'无需对账'};
// 这张表同时供日志页的 BillAmount 使用，漏一个码就会让英文键直接出现在页面上；
// 与 consumption.ts 的 pauseReason 同义措辞必须一致，避免同一原因两套说法。
const errors:Record<string,string>={management_identity_changed:'管理身份已更换，旧补账已隔离',account_deleted:'账号已删除，保留历史费用',management_credential_required:'缺少账号管理凭证',upstream_unauthorized:'管理凭证已失效',upstream_forbidden:'上游拒绝访问',upstream_rate_limited:'上游限流，等待冷却',upstream_unavailable:'上游暂不可用',upstream_response_read_failed:'上游日志读取超时或中断，等待退避重试',upstream_response_too_large:'上游日志页超过大小限制，请缩小分页',upstream_invalid_pagination:'分页结果不完整，等待重查',upstream_defense_or_invalid_response:'上游防护或响应格式异常',upstream_client_request_id_missing:'缺少 X-Client-Request-ID，无法精确对账',upstream_response_missing:'尝试超时或被中断，无法计入金额',upstream_request_id_missing:'上游未返回请求 ID',reconciliation_window_expired:'已超过 7 天自动回补期',amount_missing:'上游记录缺少金额',platform_ledger_not_supported:'该平台没有对账台账',invalid_site:'站点地址无效',upstream_invalid_usage_payload:'上游账单格式异常',upstream_invalid_usage_record:'上游账单格式异常',upstream_ignored_date_filter:'上游忽略日期过滤',upstream_invalid_cost:'上游金额字段无效'};
const usd=(v:string)=>v.includes('.')?v.replace(/0+$/,'').replace(/\.$/,''):v;
// 上游按输入 / 输出 / 缓存读 / 缓存写分别计价：四段之和才是标准费用，标准费用再乘
// 该行倍率才是实际计费。缺任何一段就只显示 —，不补 0，也不把四段之和当成已知合计；
// 对不上时由 costCheck 给出橙色说明，而不是悄悄改掉上游报的金额。
const costParts=(b:UpstreamBilling)=>[b.inputCostUsd,b.outputCostUsd,b.cacheReadCostUsd,b.cacheCreationCostUsd];
const costComplete=(b:UpstreamBilling)=>costParts(b).every(v=>v!=null);
const costLine=(b:UpstreamBilling)=>`输入 ${usdPrecise(b.inputCostUsd)} + 输出 ${usdPrecise(b.outputCostUsd)} + 缓存读 ${usdPrecise(b.cacheReadCostUsd)} + 缓存写 ${usdPrecise(b.cacheCreationCostUsd)}`;
const costListed=(b:UpstreamBilling)=>(costComplete(b)?'= 标准 ':'分段不全，合计未知 · 上游标准费用 ')+usdPrecise(b.listedCostUsd);
const costActual=(b:UpstreamBilling)=>`× 倍率 ${rateText(b.rateMultiplier)} = 实际 ${usdPrecise(b.actualCostUsd)}`;
export function CostBreakdown({billing}:{billing?:UpstreamBilling}){
 if(!billing)return <span className="muted">上游账单未入账，暂无费用构成</span>;
 return <span className="log-numeric">
  {costLine(billing)}
  <div className="muted">{costListed(billing)} · {costActual(billing)}</div>
  {billing.costCheck==='components_mismatch'&&<Tag color="orange">构成合计与上游标准费用不一致</Tag>}
  {billing.costCheck==='rate_mismatch'&&<Tag color="orange">标准费用×倍率与上游实际费用不一致</Tag>}
 </span>;
}
// 金额列在表格里很窄，同一组等式放进原生 title：悬停即可对照构成。
const costSummary=(b:UpstreamBilling)=>costParts(b).some(v=>v!=null)||b.rateMultiplier!=null
 ?`费用构成（USD）：${costLine(b)}\n${costListed(b)} · ${costActual(b)}\n— 表示上游没有提供该项，不按 0 计算`
 :'';
const statusText=(b:UpstreamBilling)=>b.status==='unmatchable'?billingUnmatchableText(b.reconcileError):labels[b.status]||b.status;
export function BillAmount({billing}:{billing?:UpstreamBilling}){
 if(!billing)return <span>等待排队</span>;
 const zero=billingZeroUsage(billing);
 const reason=billing.reconcileError?(errors[billing.reconcileError]||billing.reconcileError):'';
 return <span title={[costSummary(billing),reason,zero].filter(Boolean).join('\n')||undefined}>{billing.actualCostUsd!=null?'$'+usd(billing.actualCostUsd):<Tag color={billing.status==='matched'?'green':billing.status==='pending'?'blue':billing.status==='paused'||billing.status==='detached'?'orange':'default'}>{statusText(billing)}</Tag>}{billing.costSource==='quota_derived'&&<Tag>额度换算</Tag>}{billing.costSource==='rate_derived'&&<Tag>按倍率派生</Tag>}{/* 表格里这一列只有 94px：原因压到两行，全文放在悬浮提示里，否则每行都被撑成五六行高。 */}<div className="muted log-cost-reason" title={reason||undefined}>{reason}</div>{zero&&<div className="log-cost-note">上游记 0</div>}</span>;
}
export function BillUsage({billing}:{billing:UpstreamBilling}){
 const zero=billingZeroUsage(billing);
 return billing.status==='matched'?<span>普通输入 {num(billing.input)} / 输出 {num(billing.output)} / 缓存读 {num(billing.cacheRead)} / 缓存写 {num(billing.cacheCreation)}<div className="muted">Sub2API 日志实报 · {formatTime(billing.matchedAt)}{billing.listedCostUsd!=null?' · 原价 $'+usd(billing.listedCostUsd):''}</div>{zero&&<div className="log-cost-note">{zero}</div>}</span>:<span><BillAmount billing={billing}/>{billing.nextAttemptAt&&<div className="muted">最早下次查询：{formatTime(billing.nextAttemptAt)}</div>}</span>;
}
export default function BillingPanel(){
 const q=useQuery({queryKey:['billing-sync'],queryFn:()=>api<BillingSyncAccount[]>('/billing-sync'),refetchInterval:15000});
 const[selected,setSelected]=useState<BillingSyncAccount>();const[form]=Form.useForm();const{message}=App.useApp();const client=useQueryClient();
 const options=useMutation({mutationFn:({id,pageSize}:{id:number;pageSize:number})=>api('/accounts/'+id+'/billing-options',{method:'PUT',body:JSON.stringify({pageSize})}),onSuccess:()=>{client.invalidateQueries({queryKey:['billing-sync']});message.success('分页大小已保存，预算与冷却保持生效');},onError:e=>message.error(e.message)});
 const resume=useMutation({mutationFn:(id:number)=>api('/accounts/'+id+'/billing-resume',{method:'POST',body:'{}'}),onSuccess:()=>{client.invalidateQueries({queryKey:['billing-sync']});message.success('已恢复排队；冷却与请求预算仍生效');},onError:e=>message.error(e.message)});
 const credential=useMutation({mutationFn:(v:{accessToken:string;refreshToken?:string})=>api<{ok:boolean;refreshToken?:string}>('/accounts/'+selected!.accountId+'/credential',{method:'PUT',body:JSON.stringify({accessToken:v.accessToken.trim(),refreshToken:v.refreshToken?.trim()||undefined})}),onSuccess:result=>{form.resetFields();setSelected(undefined);message.success(result.refreshToken==='stored'?'整套凭证已更新，托管续期继续；请到账号管理重新同步并核验 Key':result.refreshToken==='unchanged'?'Access Token 与已保存的一致，没有改动':'Access Token 已更新；未填 Refresh Token，托管续期已停用；请到账号管理重新同步并核验 Key');client.invalidateQueries({queryKey:['billing-sync']});},onError:e=>message.error(e.message)});
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
 <Alert type="info" showIcon title="低频增量采集，不重复调用模型" description="每5分钟启动一轮，轮内按时间和ID倒序逐页采集；时间、ID同时命中上轮检查点才结束。默认每页20条（可选50/100），页间至少1分钟加抖动，账号12次/小时、同源30次/小时。命中缓存后删除，最多保存24小时。展开账号查看每个模型/日期的页码和检查点；刷新本页只读本地状态。"/>
 <Alert type="warning" showIcon title="防护与错误会停止或延后采集" description="401/403/防护页暂停；429 遵守 Retry-After 且至少冷却 15 分钟。手动恢复不清空预算与冷却。美元实际费用暂不直接冲抵本地记账单位的额度。"/>
 {q.error&&<Alert type="error" title={q.error.message}/>}
 <Table<BillingSyncAccount> expandable={{expandedRowRender:v=><BillingScopes accountId={v.accountId}/>}} rowKey="accountId" loading={q.isPending} dataSource={q.data} scroll={{x:1050}} columns={[
 {title:'站点 / 账号',render:(_,v)=><>{v.siteName} / {v.accountName}</>},
 {title:'待匹配 / 已匹配',render:(_,v)=><>{v.pending} / {v.matched}</>},
 {title:'状态',render:(_,v)=><><Tag color={v.paused?'orange':'green'}>{v.paused?'已暂停':v.scanningScopes?'继续翻页':'等待增量检查'}</Tag>{v.approximateScopes>0&&<Tag color="gold">存在近似覆盖</Tag>}</>},
 {title:'临时缓存',render:(_,v)=><>{v.cacheRecords} 条<div className="muted">最长 24 小时 · 命中清理</div></>},
 {title:'最近检查点',render:(_,v)=>formatTime(v.checkpointAt)},
 {title:'原因',render:(_,v)=>errors[v.lastError]||v.lastError||'—'},
 {title:'每页条数',render:(_,v)=><Select style={{width:95}} value={v.pageSize} loading={options.isPending} options={[20,50,100].map(value=>({value,label:String(value)}))} onChange={pageSize=>options.mutate({id:v.accountId,pageSize})}/>},{title:'本小时账号 / 站点访问',render:(_,v)=><>{v.accountReads} / 12 · {v.originReads} / 30</>},{title:'上次处理',render:(_,v)=>formatTime(v.lastPageAt)},
 {title:'最早可查询',render:(_,v)=>formatTime(v.nextAllowedAt)},
 {title:'操作',render:(_,v)=><Space><Button onClick={()=>{form.resetFields();setSelected(v)}}>管理凭证</Button><Button disabled={!v.paused} loading={resume.isPending} onClick={()=>resume.mutate(v.accountId)}>恢复排队</Button></Space>}
 ]}/>
 <Modal title={selected?.accountName+' · 更新整套管理凭证'} open={!!selected} onCancel={()=>{form.resetFields();setSelected(undefined)}} onOk={()=>form.submit()} confirmLoading={credential.isPending} destroyOnHidden>
 <Form form={form} layout="vertical" onFinish={v=>credential.mutate(v)}><Alert type="info" title="此处是账号登录凭证，不是模型调用 Key" description="上游签发的是一整套凭证：Access Token 与 Refresh Token 一起填写、一次提交；未填 Refresh Token 会清掉旧值，托管续期随之失效。验证为同一上游用户时按续期处理，保留同步快照与计费核验；无法验证时按换绑处理，清除旧上游 Key 映射与计费确认并隔离未完成补账，已匹配费用保留。更新后请到账号管理重新同步并核验计费，保存后不回显凭证。"/><Form.Item name="accessToken" label="账号管理 Access Token" rules={[{required:true},{max:8192}]}><Input.Password autoComplete="new-password"/></Form.Item><Form.Item name="refreshToken" label="配套 Refresh Token（建议一起填写）" extra={refreshTokenHelp} rules={[{max:8192}]}><Input.Password autoComplete="new-password"/></Form.Item></Form></Modal>
 </Space>;
}
