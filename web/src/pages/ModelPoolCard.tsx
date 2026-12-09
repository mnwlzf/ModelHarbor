import {Button,Empty,Modal,Space,Tag} from 'antd';
import {BranchesOutlined,RightOutlined} from '@ant-design/icons';
import {Link} from 'react-router-dom';
import {num,protocolOptions,reasonText,strategies,type PoolModelSummary,type PoolSourceSummary} from '../api';
import ProtocolCapabilities from '../components/ProtocolCapabilities';
import {poolModelState,poolState} from '../pool-status';
import {probeFlowLink,firstBlockedProbe} from '../probeFlowText';
import {formatTime} from '../time';
// A source whose site/account rows are gone must read as one natural phrase,
// never with a dangling separator or placeholder.
const sourceTitle=(info:PoolSourceSummary|undefined)=>{const names=[info?.siteName,info?.accountName].filter((name):name is string=>!!name);return names.length?names.join(' / '):'来源已删除';};
const protocolName=(p:string)=>protocolOptions.find(v=>v.value===p)?.label||p;

export default function ModelPoolCard({model,sources,expanded,onToggle,onSchedule,id}:{model:PoolModelSummary;sources:Map<number,PoolSourceSummary>;expanded:boolean;onToggle:()=>void;onSchedule:()=>void;id:string}){
 const state=poolModelState(model.state);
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
  // 反向入口：/probe-flow?tab=timeline&tokenId={token.id}&model={model}
  const firstHolder=holders[0]?.tokenId;
  const recordLink=probeFlowLink({tab:'timeline',tokenId:firstHolder,model:model.name});
  // 「为什么不可用」跟着真正受阻的来源与协议走。旧实现写死 holders[0]+status=failed：
  // 多 Key 时可能选中一把完全正常的 Key，而计费/冷却类阻塞没有 failed 事件，点进去
  // 只会落到空时间线。没有受阻项时 blockedLink 为空，入口整个不渲染。
  const blocked=firstBlockedProbe(holders);
  // 只有 probe_failed 才有该模型的事件；计费/冷却/停用类阻塞没有 model 维度的
  // 事件，带 model 会让后端把 decisions 全部过滤掉，时间线显示空白。所以 model
  // 只在真正探测失败时携带，其余阻塞按 Key 维度展示。
  const blockedLink=blocked&&probeFlowLink({tab:'timeline',tokenId:blocked.tokenId,model:blocked.status==='failed'?model.name:undefined,status:blocked.status});
 // 没有 ready 协议时的空位文案跟 model.state 走：受阻模型（如来源站点全部停用）
 // 必须写受阻原因，否则会退化成"未验证（尚无有效探测证据）"掩盖真实原因。
 return <article className={`model-pool-tile state-${model.state}`} style={{display:'block'}}>
  <button type="button" className="model-pool-tile-toggle" onClick={onToggle} aria-haspopup="dialog" aria-label={model.name+'，查看模型详情'} id={id+'-heading'}>
   <span className="model-pool-tile-top"><span className="model-pool-glyph"><BranchesOutlined/></span><span className="model-pool-title"><strong>{model.name}</strong><span>{model.routeId?`入口 #${model.routeId} · v${model.routeVersion}`:'通过探测后自动生成入口'}</span></span><Tag className="model-pool-state" color={state.color} title={state.detail}>{state.toneLabel}</Tag><span className="model-pool-expand-icon"><RightOutlined/></span></span>
   <span className="model-pool-tile-status"><span className="model-pool-ready"><strong>{model.readySources}</strong><em>/ {holderCount}</em><span>Key 可用</span></span><span className="model-pool-ready-note">{holderCount?'（仅统计目录含此模型的 Key）':'（没有 Key 目录含此模型）'}</span><span className="model-pool-meter"><i style={{width:readyPercent+'%'}}/></span></span>
   <span className="model-pool-protocols"><span className="model-pool-row-label">协议</span>{protocols.length?protocols.map(p=><Tag key={p} color="blue">{protocolName(p)} · 基础对话</Tag>):<span className="model-pool-empty">{state.tone==='blocked'?state.label:poolState('probe_required').label}</span>}</span>
   <span className="model-pool-tile-meta"><span><span>来源站点</span><strong title={sites.join('、')}>{sites.join('、')||'—'}</strong></span><span><span>调度策略</span><strong>{strategies.find(s=>s.value===model.strategy)?.label||'待生成'}</strong></span></span>
   <span className="model-pool-tile-bottom"><span>{last?'最近探测 '+formatTime(last):'尚未探测'}</span><span>查看详情 <RightOutlined/></span></span>
  </button>
  <div className="model-pool-tile-actions" style={{display:'flex',gap:12,alignItems:'center',padding:'0 18px 14px'}}>
   <Link to={recordLink} className="model-pool-source-link">探测记录<RightOutlined/></Link>
   {state.tone==='blocked'&&blockedLink&&<Link to={blockedLink} className="model-pool-source-link" style={{color:'#cf1322'}}>为什么不可用<RightOutlined/></Link>}
  </div>
  <Modal className="model-pool-modal" title={<span className="model-pool-modal-title"><BranchesOutlined/><span>{model.name}</span><Tag color={state.color} title={state.detail}>{state.toneLabel}</Tag>{state.tone==='blocked'&&blockedLink&&<Link to={blockedLink} style={{marginLeft:8,color:'#cf1322',fontSize:13}}>为什么不可用</Link>}</span>} open={expanded} onCancel={onToggle} width={1000} style={{top:64}} styles={{body:{maxHeight:'70vh',overflowY:'auto'}}} destroyOnHidden footer={<><Button onClick={onToggle}>关闭</Button><Button type="primary" disabled={!model.routeId} onClick={()=>{onToggle();onSchedule()}}>调度与分发</Button></>}>
  <section className="model-pool-tile-detail" id={id+'-detail'}>
   <div className="model-pool-detail-toolbar"><div><strong>来源与协议详情</strong><span>{holderCount} 把 Key 含此模型{others.length?` · 另有 ${others.length} 把不含，不计入可用统计`:''} · 探测配置在对应上游 Key 管理</span></div></div>
   {model.sources.length?<div className="model-pool-source-grid">{[...holders,...others].map(source=>{
    const info=sources.get(source.tokenId);const url=info?`/sites?siteId=${info.siteId}&segment=keys&modelKey=${info.tokenId}&keyTab=pool`:'/sites';
    return <section className={'model-pool-source-card'+(source.holds?'':' is-excluded')} key={source.tokenId}>
     <div className="model-pool-source-heading"><div><strong>{sourceTitle(info)}</strong><span>{info?.tokenName||`Key #${source.tokenId}`} · {source.available?'目录已列出':'目录未列出'}{source.holds?'':' · 不含此模型'}</span></div><Space size={8} wrap><Link to={probeFlowLink({tab:'timeline',tokenId:source.tokenId,model:model.name})} className="model-pool-source-link">探测记录</Link><Link to={url} className="model-pool-source-link">管理此 Key<RightOutlined/></Link></Space></div>
     {source.holds?<div className="model-pool-probe-list">{source.protocols.map(p=>{const probe=poolState(p.routeState);return <div className="model-pool-probe" key={p.protocol}>
      <div className="model-pool-probe-title"><strong>{protocolName(p.protocol)}</strong><Tag color={probe.color} title={probe.detail}>{probe.label}</Tag></div>
      <div className="model-pool-probe-caps"><ProtocolCapabilities probe={p}/></div>
      <dl><div><dt>最近探测</dt><dd>{formatTime(p.testedAt)}</dd></div><div><dt>有效至</dt><dd>{p.supportStatus==='supported'?'永久（失败即切换）':formatTime(p.validUntil)}</dd></div><div><dt>探测 HTTP / 用时</dt><dd>{p.testedAt?`${p.httpStatus||'—'} / ${p.durationMs} ms`:'—'}</dd></div>
       {/* 探测证据只说明探针看到了什么；这一行是真实请求最近一次的状态码，
           两者可能不一致（探针通过但真实请求 429），必须分开显示。 */}
       <div><dt>最近流量</dt><dd>{p.trafficAt?`${p.trafficHttpStatus||'—'} / ${p.trafficDurationMs} ms @ ${formatTime(p.trafficAt)}`:'暂无流量'}</dd></div>
       {p.trafficAt&&p.trafficErrorCode&&<div><dt>流量原因</dt><dd>{reasonText(p.trafficErrorCode)}</dd></div>}
       <div><dt>用量（入 / 出）</dt><dd>{p.testedAt?`${num(p.input)} / ${num(p.output)}`:'—'}</dd></div></dl>
      {p.errorCode&&<p className="pool-probe-error">{reasonText(p.errorCode)}</p>}
     </div>;})}</div>:<p className="model-pool-excluded">{source.available?'此 Key 已手动排除该模型':'此 Key 的上游目录不包含该模型'}，不计入可用 Key 统计。</p>}
    </section>;
   })}</div>:<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="当前没有 Key 来源，等待上游重新发现并探测"/>}
  </section>
  </Modal>
 </article>;
}
