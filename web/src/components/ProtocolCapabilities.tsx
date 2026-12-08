import {Space,Tag,Tooltip} from 'antd';
import {num,protocolOptions,reasonText,type ModelPoolProbe} from '../api';
import {formatTime} from '../time';

const names:Record<string,string>={basic:'基础对话',streaming:'流式',tools:'工具调用',toolRoundtrip:'工具闭环',streamingTools:'流式工具',reasoning:'思考内容',streamingReasoning:'流式思考',reasoningTools:'思考工具闭环',continuation:'状态续接',multimodal:'图片/文件输入',webSearch:'联网搜索'};
const statusName:Record<string,string>={passed:'已验证',failed:'未通过',retry:'暂时失败',expired:'已过期',unverified:'未验证'};
const featureNames:Record<string,string>={basic:'基础对话',streaming:'流式',tools:'工具调用',tool_roundtrip:'工具闭环',streaming_tools:'流式工具',reasoning:'可见思考',streaming_reasoning:'流式思考',reasoning_tools:'思考工具闭环',continuation:'会话续接',multimodal:'图片/文件输入',web_search:'联网搜索'};
const protocolName=(p:string)=>protocolOptions.find(v=>v.value===p)?.label||p;

export default function ProtocolCapabilities({probe,compact=false}:{probe:ModelPoolProbe;compact?:boolean}){
 const capabilities=probe.capabilities;
 return <div><Space size={[2,4]} wrap>{Object.entries(names).filter(([key])=>!compact||!['reasoning','continuation'].includes(key)).map(([key,label])=>{
  const status=capabilities?.[key as keyof typeof capabilities]||'unverified';
  return <Tooltip key={key} title={label+'：'+(statusName[status]||status)}><Tag color={status==='passed'?'green':status==='failed'?'orange':'default'}>{label} · {statusName[status]||status}</Tag></Tooltip>;
 })}</Space>
 {!compact&&!!probe.compatibility?.length&&<div style={{marginTop:8}}><span className="muted">兼容转换链（客户端 → 上游）</span><div><Space size={[2,4]} wrap>{probe.compatibility.map(v=><Tooltip key={v.clientProtocol+v.feature} title={`${v.testedAt?formatTime(v.testedAt):'未验证'}${v.errorCode?' · '+v.errorCode:''}`}><Tag color={v.status==='passed'?'blue':'default'}>{protocolName(v.clientProtocol)} → {protocolName(v.upstreamProtocol)} · {featureNames[v.feature]||v.feature} · {statusName[v.status]||v.status}</Tag></Tooltip>)}</Space></div></div>}
 {!compact&&!!(probe.evidence?.length||probe.compatibility?.length)&&<details style={{marginTop:8}}><summary className="muted">查看各项验证数据与关联 ID</summary>{[...(probe.evidence||[]),...(probe.compatibility||[])].map(v=><div key={v.clientProtocol+v.upstreamProtocol+v.feature} style={{padding:'8px 0',borderBottom:'1px solid var(--ant-color-border-secondary, #eee)',overflowWrap:'anywhere'}}><strong>{protocolName(v.clientProtocol)} → {protocolName(v.upstreamProtocol)} · {featureNames[v.feature]||v.feature}</strong> <Tag>{v.source==='business_request'?'业务请求验证':'主动探测'}</Tag><div className="muted">{statusName[v.status]||v.status} · {v.testedAt?formatTime(v.testedAt):'—'} · HTTP {v.httpStatus||'—'} · {v.durationMs??'—'} ms · 输入 {num(v.usage?.input)} / 输出 {num(v.usage?.output)}</div>{v.errorCode&&<div>{reasonText(v.errorCode)}</div>}<div className="muted">请求 ID：{v.upstreamRequestId||'—'}<br/>账单关联 ID：{v.upstreamClientRequestId||'—'}</div></div>)}</details>}
 </div>;
}
