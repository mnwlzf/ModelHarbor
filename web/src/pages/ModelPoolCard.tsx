import {Button,Empty,Modal,Tag} from 'antd';
import {BranchesOutlined,RightOutlined} from '@ant-design/icons';
import {Link} from 'react-router-dom';
import {num,protocolOptions,reasonText,strategies,type PoolModelSummary,type PoolSourceSummary} from '../api';
import ProtocolCapabilities from '../components/ProtocolCapabilities';

// Three distinct outcomes must not be merged into one label: "未验证" means the
// capability was never proven, "受阻" means something concrete stops it, and
// only "可用" means the key can serve requests right now.
const states:Record<string,{label:string;color:string}>={ready:{label:'有可用通道',color:'green'},pending:{label:'待验证',color:'processing'},blocked:{label:'受阻（详见来源原因）',color:'default'},conflict:{label:'受阻（名称冲突）',color:'red'},failed:{label:'受阻（探测失败）',color:'orange'},retired:{label:'无来源',color:'default'}};
const sourceStates:Record<string,string>={ready:'可用（已入池）',probe_required:'未验证（尚未探测）',awaiting_join:'未验证（入口未同步）',billing_required:'未验证（余额计费未确认）',upstream_recovery_pending:'未验证（冷却结束待复测）',upstream_status_unverified:'未验证（上游状态未核验）',upstream_status_expired:'未验证（上游状态快照已过期）',request_capability_unverified:'未验证（该能力未验证）',upstream_cooldown:'受阻（上游冷却中）',probe_failed:'受阻（探测失败）',name_conflict:'受阻（名称冲突）',route_disabled:'受阻（入口停用）',source_disabled:'受阻（来源停用）',model_disabled:'受阻（模型排除）',model_missing:'受阻（上游未列出）',pool_disabled:'受阻（自动维护关闭）',protocol_disabled:'受阻（协议未选）',upstream_account_unavailable:'受阻（上游账号不可用）',upstream_balance_exhausted:'受阻（上游余额不足）',request_capability_failed:'受阻（该能力曾失败）'};
const blockedStates=new Set(['upstream_cooldown','probe_failed','name_conflict','route_disabled','source_disabled','model_disabled','model_missing','pool_disabled','protocol_disabled','upstream_account_unavailable','upstream_balance_exhausted','request_capability_failed']);
const probeTagColor=(state:string)=>state==='ready'?'green':blockedStates.has(state)?'orange':'default';
// A source whose site/account rows are gone must read as one natural phrase,
// never with a dangling separator or placeholder.
const sourceTitle=(info:PoolSourceSummary|undefined)=>{const names=[info?.siteName,info?.accountName].filter((name):name is string=>!!name);return names.length?names.join(' / '):'来源已删除';};
const stamp=(v:string)=>v?new Date(v).toLocaleString():'—';
const protocolName=(p:string)=>protocolOptions.find(v=>v.value===p)?.label||p;

export default function ModelPoolCard({model,sources,expanded,onToggle,onSchedule,id}:{model:PoolModelSummary;sources:Map<number,PoolSourceSummary>;expanded:boolean;onToggle:()=>void;onSchedule:()=>void;id:string}){
 const state=states[model.state]||states.blocked;
 // "N / M Key 可用" only makes sense when M counts the keys that actually carry
 // this model. Keys that never listed it, lost it upstream or excluded it stay
 // in the detail list as explanations, but never in the denominator.
 const holders=model.sources.filter(s=>s.holds);
 const others=model.sources.filter(s=>!s.holds);
 const holderCount=model.holderSources;
 const protocols=[...new Set(holders.flatMap(s=>s.protocols.filter(p=>p.routeState==='ready').map(p=>p.protocol)))];
 const sites=[...new Set(holders.map(s=>sources.get(s.tokenId)?.siteName).filter(Boolean))];
 const last=holders.flatMap(s=>s.protocols).map(p=>p.testedAt).filter(Boolean).sort().at(-1);
 const readyPercent=holderCount?Math.round(model.readySources/holderCount*100):0;
 return <article className={`model-pool-tile state-${model.state}`}>
  <button type="button" className="model-pool-tile-toggle" onClick={onToggle} aria-haspopup="dialog" aria-label={model.name+'，查看模型详情'} id={id+'-heading'}>
   <span className="model-pool-tile-top"><span className="model-pool-glyph"><BranchesOutlined/></span><span className="model-pool-title"><strong>{model.name}</strong><span>{model.routeId?`入口 #${model.routeId} · v${model.routeVersion}`:'通过探测后自动生成入口'}</span></span><Tag className="model-pool-state" color={state.color}>{state.label}</Tag><span className="model-pool-expand-icon"><RightOutlined/></span></span>
   <span className="model-pool-tile-status"><span className="model-pool-ready"><strong>{model.readySources}</strong><em>/ {holderCount}</em><span>Key 可用</span></span><span className="model-pool-ready-note">{holderCount?'（仅统计目录含此模型的 Key）':'（没有 Key 目录含此模型）'}</span><span className="model-pool-meter"><i style={{width:readyPercent+'%'}}/></span></span>
   <span className="model-pool-protocols"><span className="model-pool-row-label">协议</span>{protocols.length?protocols.map(p=><Tag key={p} color="blue">{protocolName(p)} · 基础对话</Tag>):<span className="model-pool-empty">尚无通过基础验证的协议</span>}</span>
   <span className="model-pool-tile-meta"><span><span>来源站点</span><strong title={sites.join('、')}>{sites.join('、')||'—'}</strong></span><span><span>调度策略</span><strong>{strategies.find(s=>s.value===model.strategy)?.label||'待生成'}</strong></span></span>
   <span className="model-pool-tile-bottom"><span>{last?'最近探测 '+stamp(last):'尚未探测'}</span><span>查看详情 <RightOutlined/></span></span>
  </button>
  <Modal className="model-pool-modal" title={<span className="model-pool-modal-title"><BranchesOutlined/><span>{model.name}</span><Tag color={state.color}>{state.label}</Tag></span>} open={expanded} onCancel={onToggle} width={1000} style={{top:64}} styles={{body:{maxHeight:'70vh',overflowY:'auto'}}} destroyOnHidden footer={<><Button onClick={onToggle}>关闭</Button><Button type="primary" disabled={!model.routeId} onClick={()=>{onToggle();onSchedule()}}>调度与分发</Button></>}>
  <section className="model-pool-tile-detail" id={id+'-detail'}>
   <div className="model-pool-detail-toolbar"><div><strong>来源与协议详情</strong><span>{holderCount} 把 Key 含此模型{others.length?` · 另有 ${others.length} 把不含，不计入可用统计`:''} · 探测配置在对应上游 Key 管理</span></div></div>
   {model.sources.length?<div className="model-pool-source-grid">{[...holders,...others].map(source=>{
    const info=sources.get(source.tokenId);const url=info?`/sites?siteId=${info.siteId}&segment=keys&modelKey=${info.tokenId}&keyTab=pool`:'/sites';
    return <section className={'model-pool-source-card'+(source.holds?'':' is-excluded')} key={source.tokenId}>
     <div className="model-pool-source-heading"><div><strong>{sourceTitle(info)}</strong><span>{info?.tokenName||`Key #${source.tokenId}`} · {source.available?'目录已列出':'目录未列出'}{source.holds?'':' · 不含此模型'}</span></div><Link to={url} className="model-pool-source-link">管理此 Key<RightOutlined/></Link></div>
     {source.holds?<div className="model-pool-probe-list">{source.protocols.map(p=><div className="model-pool-probe" key={p.protocol}>
      <div className="model-pool-probe-title"><strong>{protocolName(p.protocol)}</strong><Tag color={probeTagColor(p.routeState)}>{sourceStates[p.routeState]||reasonText(p.routeState)}</Tag></div>
      <div className="model-pool-probe-caps"><ProtocolCapabilities probe={p}/></div>
      <dl><div><dt>最近探测</dt><dd>{stamp(p.testedAt)}</dd></div><div><dt>有效至</dt><dd>{stamp(p.validUntil)}</dd></div><div><dt>HTTP / 用时</dt><dd>{p.testedAt?`${p.httpStatus||'—'} / ${p.durationMs} ms`:'—'}</dd></div><div><dt>用量（入 / 出）</dt><dd>{p.testedAt?`${num(p.input)} / ${num(p.output)}`:'—'}</dd></div></dl>
      {p.errorCode&&<p className="pool-probe-error">{reasonText(p.errorCode)}</p>}
     </div>)}</div>:<p className="model-pool-excluded">{source.available?'此 Key 已手动排除该模型':'此 Key 的上游目录不包含该模型'}，不计入可用 Key 统计。</p>}
    </section>;
   })}</div>:<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="当前没有 Key 来源，等待上游重新发现并探测"/>}
  </section>
  </Modal>
 </article>;
}
