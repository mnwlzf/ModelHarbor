import {useMemo,useState} from 'react';
import {Alert,App,Button,Descriptions,Drawer,Empty,Form,Input,InputNumber,Modal,Popconfirm,Select,Skeleton,Space,Switch,Table,Tabs,Tag,Tooltip,Typography} from 'antd';
import {ReloadOutlined,SearchOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {limitText} from '../../limits';
import {api,ApiError,isVersionConflict,money,reasonText,strategies,type DownstreamKey,type KeyPolicy,type KeyPreview,type KeySources,type ModelCatalog,type ProxyRequest,type RequestPage,type Route,type SourceRules} from '../../api';
import {evaluateCatalog,previewReasonText} from '../../model-preview';
import {normalizeScope,summarizeScope,type ModelScope} from '../../modelmatch';
import {emptyRules,emptySelection,indexSources,selectionPayload,sourceCoverage,type SourceSelection} from '../../source-tree';
import SourceTreePicker,{SourceTreeView} from '../../components/SourceTreePicker';
import ModelScopeEditor from '../../components/ModelScopeEditor';
import {statusInfo} from '../../log-view';
import {businessZoneSuffix,formatDuration,formatTime,inputTime,relativeTime,TIME_PLACEHOLDER,toApiTime} from '../../time';

// 额度占用：预算为空表示不限；预算 0 表示拒绝任何消费，两者不能混为一谈。
function UsageCell({value}:{value:DownstreamKey}){
  const used=money(value.usedMicro);
  const requests=<span className="muted">{value.requestCount} 次请求</span>;
  if(value.budgetMicro==null)return <span className="key-usage"><span>{used} <span className="muted">/ 不限</span></span>{requests}</span>;
  if(value.budgetMicro===0)return <Tooltip title="预算 0 表示不允许任何消费，与留空（不限）不同"><span className="key-usage"><span className="cost-red">额度 0 · 不允许消费</span>{requests}</span></Tooltip>;
  const percent=Math.min(100,Math.round(value.usedMicro/value.budgetMicro*100));
  return <span className="key-usage"><span>{used} <span className="muted">/ {money(value.budgetMicro)}</span></span><span className="key-usage-bar"><span style={{width:percent+'%'}}/></span><span className="muted">{value.requestCount} 次请求 · 已用 {percent}%</span></span>;
}

// 密钥面板：签发、轮换和再次查看共用同一处，调用地址一并给出，方便直接发给下游。
function SecretPanel({secret}:{secret:string}){
  return <>
    <Typography.Paragraph copyable={{text:secret}} style={{overflowWrap:'anywhere',fontFamily:'Consolas,monospace',marginBottom:12}}>{secret}</Typography.Paragraph>
    <Descriptions size="small" column={1} items={[
      {key:'base',label:'调用地址',children:<Typography.Text copyable={{text:window.location.origin+'/v1'}}>{window.location.origin}/v1</Typography.Text>},
      {key:'auth',label:'鉴权方式',children:'Authorization: Bearer <上面的密钥>'},
    ]}/>
    <Alert style={{marginTop:12}} type="info" showIcon title="可以随时再次查看" description="完整密钥保存在本机（主密钥加密），在列表的「密钥」或详情里都能再次复制。"/>
  </>;
}

function KeyStatusTag({row}:{row:DownstreamKey}){
  if(row.revoked)return <Tag>已吊销</Tag>;
  return <Tag color={row.enabled?'green':'default'}>{row.enabled?'已启用':'已停用'}</Tag>;
}

// 模型范围：优先用服务端汇总的 modelsSummary；旧响应没有该字段时按 scope/models 现算。
const scopeOf=(row:KeyPolicy):ModelScope=>{
  if(row.scope)return {mode:row.scope.mode,allow:row.scope.allow??[],exclude:row.scope.exclude??[]};
  const models=(row.models??[]).map(name=>name.trim()).filter(Boolean);
  return models.length>0?{mode:'allow',allow:models,exclude:[]}:{mode:'all',allow:[],exclude:[]};
};
const selectionOf=(row:{siteIds:number[];accountIds:number[];tokenIds:number[];sourceRules?:SourceRules}):SourceSelection=>({siteIds:row.siteIds,accountIds:row.accountIds,tokenIds:row.tokenIds,rules:row.sourceRules??emptyRules});
const microToUnits=(value:number|null|undefined)=>value==null?null:Number((value/1e6).toFixed(6));
const unitsToMicro=(value:number|null|undefined)=>value==null?null:Math.round(Number(value)*1e6);

// 4xx 是服务端对这份草稿的明确拒绝（规则写错、来源范围过大等），不是「校验暂不可用」：
// 再提交保存只会拿到同一个 400，所以就地停下。只有网络故障和 5xx 才降级为本地预览。
const isDraftRejection=(error:unknown):error is ApiError=>error instanceof ApiError&&error.status>=400&&error.status<500;

// 兼容字段 models：现在的后端会逐条校验「是合法模型名且存在于路由」，所以只能放
// 字面量规则；glob / re: 规则放进去会被 invalid_models 拒绝。新版后端在 scope 存在时
// 以 scope 为准（domain.KeyPolicy.AllowsModel），因此这里只是给旧读端留一份精确副本。
// 联调注意：老后端没有 scope，只有 glob 规则的 Key 在老后端上等于不限制模型。
const legacyModels=(scope:ModelScope):string[]=>
  scope.mode==='allow'?(scope.allow??[]).filter(pattern=>pattern&&!pattern.includes('*')&&!pattern.includes('?')&&!pattern.startsWith('re:')):[];

type EditorValues={name:string;maxRpm:number;maxInflight:number;budget:number|null;requestBudget:number|null;expiresAt:string;minRate:number|null;maxRate:number|null;strategy:string};
type EditorSeed={values:EditorValues;source:SourceSelection;scope:ModelScope};
type KeyPayload={name:string;maxRpm:number;maxInflight:number;budgetMicro:number|null;maxRequestMicro:number|null;expiresAt:string;minRate:number|null;maxRate:number|null;strategy:string;siteIds:number[];accountIds:number[];tokenIds:number[];sourceRules:SourceRules;models:string[];scope:ModelScope};

const seedOf=(row:DownstreamKey|null):EditorSeed=>row
  ?{values:{name:row.name,maxRpm:row.maxRpm,maxInflight:row.maxInflight,budget:microToUnits(row.budgetMicro),requestBudget:microToUnits(row.maxRequestMicro),expiresAt:inputTime(row.expiresAt),minRate:row.minRate??null,maxRate:row.maxRate??null,strategy:row.strategy??''},source:selectionOf(row),scope:scopeOf(row)}
  // 签发时的默认值：RPM 与并发都不限制（0）。下游工具的用量事先估不准，默认设限
  // 只会让它们在高峰被莫名拒绝；需要限额时由运营在表单里显式填写。
  :{values:{name:'',maxRpm:0,maxInflight:0,budget:null,requestBudget:null,expiresAt:'',minRate:null,maxRate:null,strategy:''},source:emptySelection,scope:{mode:'all',allow:[],exclude:[]}};

// embedded：被「模型池与路由 → 分发 Key」页签嵌入时只藏页头；签发入口在页头里，
// 所以嵌入态由外层页签提供入口，其余列表、抽屉与编辑逻辑一行不动。
export default function DownstreamKeys({embedded=false}:{embedded?:boolean}){
  const [detail,setDetail]=useState<DownstreamKey|null>(null);
  const [secretKey,setSecretKey]=useState<DownstreamKey|null>(null);
  const [issued,setIssued]=useState('');
  const [editor,setEditor]=useState<{open:boolean;row:DownstreamKey|null}>({open:false,row:null});
  const [conflict,setConflict]=useState(false);
  const [serverPreview,setServerPreview]=useState<KeyPreview|null>(null);
  const [previewError,setPreviewError]=useState('');
  const [previewRejected,setPreviewRejected]=useState(false);
  const [search,setSearch]=useState('');
  const [statusFilter,setStatusFilter]=useState('all');
  const [page,setPage]=useState(1);
  const [pageSize,setPageSize]=useState(10);
  const {message}=App.useApp();
  const client=useQueryClient();
  const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<DownstreamKey[]>('/downstream-keys')});
  // 来源树是一次性拉全量（不再是 sites → accounts → tokens 的 N+1），签发与详情共用。
  const sourcesQuery=useQuery({queryKey:['key-sources'],queryFn:()=>api<KeySources>('/key-sources'),retry:false,staleTime:60000});
  // 模型目录只拉一次，前端本地实时求值；5 分钟过期，preview 报出新 version 时立即失效。
  const catalogQuery=useQuery({queryKey:['model-catalog'],queryFn:()=>api<ModelCatalog>('/model-catalog'),staleTime:5*60*1000,retry:false});
  // 目录接口还没上线时，用已启用路由的名字当候选模型清单（只影响规则命中数与文案）。
  const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes')});
  const fallbackNames=useMemo(()=>[...new Set((routes.data??[]).filter(r=>r.enabled).map(r=>r.name))].sort((a,b)=>a.localeCompare(b)),[routes.data]);
  const sourceIndex=useMemo(()=>indexSources(sourcesQuery.data),[sourcesQuery.data]);
  const filtered=useMemo(()=>{
    const keyword=search.trim().toLowerCase();
    return (keys.data??[]).filter(row=>{
      if(keyword&&!(row.name.toLowerCase().includes(keyword)||(row.prefix??'').toLowerCase().includes(keyword)))return false;
      if(statusFilter==='enabled')return row.enabled&&!row.revoked;
      if(statusFilter==='disabled')return !row.enabled&&!row.revoked;
      if(statusFilter==='revoked')return row.revoked;
      return true;
    });
  },[keys.data,search,statusFilter]);

  const preview=useMutation({
    // 实际倍率必须一起提交：/v1/models 会按倍率窗口过滤，漏掉这两个字段时预览会把
    // 「倍率未确认 / 超上限」的模型算成可见，和真实目录正好相反。
    mutationFn:(draft:{siteIds:number[];accountIds:number[];tokenIds:number[];scope:ModelScope;minRate:number|null;maxRate:number|null})=>api<KeyPreview>('/downstream-keys/preview',{method:'POST',body:JSON.stringify(draft)}),
    onSuccess:result=>{
      setServerPreview(result);setPreviewError('');setPreviewRejected(false);
      // 目录版本变了说明服务端刚重建过目录：本地快照立即失效，避免继续按旧名单预览。
      if(catalogQuery.data&&result.version!==catalogQuery.data.version)client.invalidateQueries({queryKey:['model-catalog']});
    },
    onError:(error:Error)=>{setServerPreview(null);setPreviewError(error.message);setPreviewRejected(isDraftRejection(error));},
  });
  const create=useMutation({
    mutationFn:(body:KeyPayload)=>api<{key:KeyPolicy;secret:string}>('/downstream-keys',{method:'POST',body:JSON.stringify(body)}),
    onSuccess:result=>{setEditor({open:false,row:null});client.invalidateQueries({queryKey:['downstream-keys']});openSecret({...result.key,hasSecret:true,requestCount:0,usedMicro:0},result.secret);},
    onError:(error:Error)=>message.error(error.message),
  });
  // 编辑走 PUT + version 乐观锁：别人改过就 409，禁止继续提交直到重新拉列表。
  const update=useMutation({
    mutationFn:(input:{id:number;version:number;body:KeyPayload})=>api<{key:KeyPolicy}>('/downstream-keys/'+input.id,{method:'PUT',body:JSON.stringify({...input.body,version:input.version})}),
    onSuccess:result=>{
      setEditor({open:false,row:null});setConflict(false);
      client.invalidateQueries({queryKey:['downstream-keys']});
      setDetail(current=>current&&current.id===result.key.id?{...current,...result.key}:current);
      message.success('已保存；密钥与历史请求不变');
    },
    onError:(error:Error)=>{
      if(isVersionConflict(error)){setConflict(true);message.error('这个 Key 已被别人修改，请刷新后重试');return;}
      message.error(error.message);
    },
  });
  const state=useMutation({mutationFn:({id,...v}:{id:number;enabled?:boolean;revoke?:boolean})=>api('/downstream-keys/'+id,{method:'PATCH',body:JSON.stringify(v)}),onSuccess:()=>client.invalidateQueries({queryKey:['downstream-keys']}),onError:(error:Error)=>message.error(error.message)});
  const remove=useMutation({mutationFn:(id:number)=>api('/downstream-keys/'+id,{method:'DELETE'}),onSuccess:()=>{client.invalidateQueries({queryKey:['downstream-keys']});setDetail(null);message.success('分发 Key 已删除，历史请求记录保留');},onError:(error:Error)=>message.error(error.message)});
  const rotate=useMutation({mutationFn:(id:number)=>api<{key:KeyPolicy;secret:string}>('/downstream-keys/'+id+'/rotate',{method:'POST',body:'{}'}),onSuccess:(result,id)=>{client.invalidateQueries({queryKey:['downstream-keys']});const fresh:DownstreamKey={...result.key,hasSecret:true,requestCount:detail?.id===id?detail.requestCount:0,usedMicro:detail?.id===id?detail.usedMicro:0};setDetail(current=>current&&current.id===id?fresh:current);openSecret(fresh,result.secret);message.success('已轮换，旧密钥立即失效，请把新密钥发给下游');},onError:(error:Error)=>message.error(error.message)});
  // 密钥按需读取且不缓存：关闭弹窗后内存里不留明文。旧版 Key 没有保存密钥，直接给轮换入口。
  const reveal=useQuery({queryKey:['downstream-secret',secretKey?.id],queryFn:()=>api<{secret:string}>('/downstream-keys/'+secretKey!.id+'/secret'),enabled:!!secretKey&&!issued&&secretKey.hasSecret,retry:false,gcTime:0,staleTime:0});
  const openSecret=(row:DownstreamKey,secret='')=>{setIssued(secret);setSecretKey(row)};
  const closeSecret=()=>{setSecretKey(null);setIssued('')};
  const unavailable=!!secretKey&&!issued&&!secretKey.hasSecret;

  const openEditor=(row:DownstreamKey|null)=>{
    setConflict(false);setServerPreview(null);setPreviewError('');setPreviewRejected(false);
    setEditor({open:true,row});
  };
  const closeEditor=()=>{setEditor({open:false,row:null});setConflict(false)};
  // 409 之后必须重新拉列表并重新加载这一行，才能再提交。
  const refreshAfterConflict=async()=>{
    const result=await keys.refetch();
    const fresh=result.data?.find(row=>row.id===editor.row?.id);
    if(!fresh){message.error('这个 Key 已不在列表里，请关闭后重新打开');return;}
    setEditor({open:true,row:fresh});setConflict(false);setServerPreview(null);setPreviewError('');setPreviewRejected(false);
    message.success('已重新拉取最新内容，请核对后再次保存');
  };
  const validateDraft=(source:SourceSelection,scope:ModelScope,minRate:number|null,maxRate:number|null)=>{
    const normalized=normalizeScope(scope);
    if(normalized.error||!normalized.scope){message.error(normalized.error||'模型范围无效');return;}
    preview.mutate({...selectionPayload(source),scope:normalized.scope,minRate:minRate??null,maxRate:maxRate??null});
  };
  const submitEditor=async(values:EditorValues,source:SourceSelection,scope:ModelScope)=>{
    const normalized=normalizeScope(scope);
    if(normalized.error||!normalized.scope){message.error(normalized.error||'模型范围无效');return;}
    const finalScope=normalized.scope;
    // 到期时间在表单里是给人看的 `2027-01-01 00:00:00`（按业务时区解释）：没被改过就原样回传服务端
    // 返回的值（不改变语义），改过才转成 RFC3339，格式不对就就地报错并阻止提交。
    const rawExpires=editor.row?.expiresAt??'';
    const typed=(values.expiresAt??'').trim();
    let expiresAt=rawExpires;
    if(typed!==inputTime(rawExpires)||!typed){
      try{expiresAt=toApiTime(typed);}catch(error){message.error((error as Error).message);return;}
    }
    const body:KeyPayload={name:values.name.trim(),maxRpm:values.maxRpm,maxInflight:values.maxInflight,budgetMicro:unitsToMicro(values.budget),maxRequestMicro:unitsToMicro(values.requestBudget),expiresAt,minRate:values.minRate??null,maxRate:values.maxRate??null,strategy:values.strategy||'',...selectionPayload(source),models:legacyModels(finalScope),scope:finalScope};
    // 提交前用服务端 preview 覆盖本地结果；接口还没上线时降级为按本地预览保存。
    let serverCount:number|null=null;
    try{
      const result=await preview.mutateAsync({...selectionPayload(source),scope:finalScope,minRate:values.minRate??null,maxRate:values.maxRate??null});
      serverCount=result.visible.length;
    }catch(error){
      if(isDraftRejection(error)){message.error('服务端拒绝了这份草稿：'+error.message);return;}
      message.warning('服务端校验暂不可用，本次按本地预览保存');
    }
    if(serverCount!=null){
      // 倍率窗口要和 preview 用同一份：服务端按它过滤来源，本地不带就会多算。
      const local=catalogQuery.data?evaluateCatalog(catalogQuery.data,source,finalScope,{minRate:values.minRate??null,maxRate:values.maxRate??null}):null;
      if(local&&local.count.visible!==serverCount)message.warning('本地预览看到 '+local.count.visible+' 个模型，服务端 '+serverCount+' 个；保存以服务端为准');
      if(serverCount===0)message.warning('服务端判定这个 Key 目前看不到任何模型，请检查来源与模型规则');
    }
    if(editor.row)update.mutate({id:editor.row.id,version:editor.row.version??0,body});
    else create.mutate(body);
  };

  const sourcesError=sourcesQuery.error?.message??'';
  const summaryOf=(row:DownstreamKey)=>{
    // 服务端给了 sourcesSummary 就用它；没有就按来源树现算覆盖范围。
    // 来源树还没加载成功（接口未上线或失败）时退回「显式授权项计数」，
    // 否则一个限定了 siteIds 的 Key 会被显示成「全部来源」。
    const coverage=sourceCoverage(selectionOf(row),sourceIndex);
    const treeLoaded=sourcesQuery.data!==undefined;
    return {
      sites:row.sourcesSummary?.sites??(treeLoaded?coverage.sites:row.siteIds.length),
      accounts:row.sourcesSummary?.accounts??(treeLoaded?coverage.accounts:row.accountIds.length),
      tokens:row.sourcesSummary?.tokens??(treeLoaded?coverage.tokens:row.tokenIds.length),
      disabled:row.sourcesSummary?.disabled??(treeLoaded?coverage.disabled:0),
    };
  };
  return <>
    {!embedded&&<div className="page-heading"><div><div className="eyebrow">CLIENT ACCESS</div><h1>分发 Key</h1><p>为工具或项目签发独立入口，按请求模型动态选择上游 Key，限制来源、模型范围、实际倍率及消费。</p></div><Button type="primary" onClick={()=>openEditor(null)}>签发 Key</Button></div>}
    <Alert type="info" showIcon title="请求时动态选择上游 Key" description="分发 Key 不绑定模型路由，也无需授权自动模型池。每次请求先按站点/账号/上游 Key（勾选 + 名字规则）确定来源范围，再按模型规则、实际倍率、预算、冷却和并发挑出真正能用的候选。来源三级之间取并集，其余限制取交集：「全部模型」或「仅指定」规则，排除规则始终优先。"/>
    {(keys.error||sourcesQuery.error)&&<Alert type="error" title={(keys.error||sourcesQuery.error)?.message}/>}
    <div className="key-toolbar">
      <Space size={10} wrap>
        <Input allowClear prefix={<SearchOutlined/>} placeholder="搜索名称 / 前缀" value={search} onChange={event=>{setSearch(event.target.value);setPage(1)}} style={{width:240}}/>
        <Select value={statusFilter} onChange={value=>{setStatusFilter(value);setPage(1)}} style={{width:130}} options={[{value:'all',label:'全部状态'},{value:'enabled',label:'启用中'},{value:'disabled',label:'已停用'},{value:'revoked',label:'已吊销'}]}/>
        <span className="muted">共 {filtered.length} 个</span>
      </Space>
      <Space size={10}>
        {/* 嵌入到「分发」页签时 page-heading 被隐藏，签发入口必须留在工具栏，
            否则这个页签只能看不能建。 */}
        {embedded&&<Button type="primary" onClick={()=>openEditor(null)}>签发 Key</Button>}
        <Button icon={<ReloadOutlined/>} loading={keys.isFetching} onClick={()=>keys.refetch()}>刷新</Button>
      </Space>
    </div>
    <Table<DownstreamKey> rowKey="id" loading={keys.isPending} dataSource={filtered} scroll={{x:1560}} locale={{emptyText:<Empty description="还没有分发 Key；签发一个给下游工具使用"/>}} pagination={{current:page,pageSize,total:filtered.length,showSizeChanger:true,pageSizeOptions:['10','20','50','100'],showTotal:count=>'共 '+count+' 个',onChange:(nextPage,nextSize)=>{setPage(nextSize!==pageSize?1:nextPage);setPageSize(nextSize);}}} columns={[
      {title:'名称 / 前缀',width:220,fixed:'left',render:(_,v)=><><strong>{v.name}</strong><div className="muted token-secret-hint">{v.prefix}…{!v.hasSecret&&<Tag style={{marginLeft:8}}>旧版密钥不可查看</Tag>}</div></>},
      {title:'状态',width:110,render:(_,v)=>v.revoked?<Tag>已吊销</Tag>:<Switch checked={v.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} onChange={enabled=>state.mutate({id:v.id,enabled})}/>},
      {title:'来源',width:210,render:(_,v)=>{const summary=summaryOf(v);const restricted=summary.sites+summary.accounts+summary.tokens>0;return restricted
        ?<span>{summary.sites} 站点 · {summary.accounts} 账号 · {summary.tokens} Key{summary.disabled>0&&<span className="muted"> · {summary.disabled} 停用</span>}</span>
        :<span className="muted">全部来源</span>;}},
      {title:'模型范围',width:230,render:(_,v)=><><div>{v.modelsSummary||summarizeScope(scopeOf(v),v.models)}</div><div className="muted">{v.visibleModelCount==null?'可见数未知（待模型目录）':'可见 '+v.visibleModelCount+' 个'}</div></>},
      {title:'RPM · 并发',width:170,render:(_,v)=><span className="muted">RPM：{limitText(v.maxRpm)} · 并发：{limitText(v.maxInflight)}</span>},
      {title:'已用 / 额度',width:210,render:(_,v)=><UsageCell value={v}/>},
      {title:'请求数',width:90,render:(_,v)=><span className="key-last-used">{v.requestCount.toLocaleString()}</span>},
      {title:'最近使用',width:130,render:(_,v)=><Tooltip title={v.lastUsedAt?formatTime(v.lastUsedAt):'这个 Key 还没有承载过请求'}><span className="key-last-used">{v.lastUsedAt?relativeTime(v.lastUsedAt):'从未使用'}</span></Tooltip>},
      {title:'创建时间',width:170,render:(_,v)=><span className="muted">{formatTime(v.createdAt)}</span>},
      {title:'到期',width:170,render:(_,v)=>v.expiresAt?<span className="muted">{formatTime(v.expiresAt)}</span>:<span className="muted">无到期</span>},
      {title:'操作',key:'ops',fixed:'right',width:230,className:'table-action-cell',render:(_,v)=><Space size={10} wrap={false}><Button type="link" onClick={()=>openSecret(v)}>密钥</Button><Button type="link" onClick={()=>setDetail(v)}>详情</Button><Button type="link" onClick={()=>openEditor(v)}>编辑</Button><Popconfirm title={'删除 '+v.name+'？'} description="删除后不可恢复，该 Key 立即失效；历史请求记录会保留。" okText="删除" cancelText="取消" onConfirm={()=>remove.mutate(v.id)}><Button type="link" danger disabled={remove.isPending}>删除</Button></Popconfirm></Space>},
    ]}/>
    <Drawer title={detail?detail.name+' · 详情':'分发 Key 详情'} open={!!detail} onClose={()=>setDetail(null)} width={820} destroyOnHidden>
      {detail&&<KeyDetail detail={detail} sources={sourcesQuery.data} sourcesError={sourcesError} catalog={catalogQuery.data} rotateLoading={rotate.isPending} onSecret={()=>openSecret(detail)} onRotate={()=>rotate.mutate(detail.id)} onEdit={()=>{setDetail(null);openEditor(detail)}}/>}
    </Drawer>
    <Drawer title={editor.row?'编辑分发 Key · '+editor.row.name:'签发下游 Key'} open={editor.open} onClose={closeEditor} width={920} destroyOnHidden>
      {editor.open&&<KeyEditor key={(editor.row?editor.row.id+':'+(editor.row.version??0):'new')} seed={seedOf(editor.row)} editing={editor.row} sources={sourcesQuery.data} sourcesLoading={sourcesQuery.isPending} sourcesError={sourcesError} catalog={catalogQuery.data} catalogLoading={catalogQuery.isPending} catalogError={catalogQuery.error?.message} fallbackNames={fallbackNames} conflict={conflict} saving={create.isPending||update.isPending} serverPreview={serverPreview} previewLoading={preview.isPending} previewError={previewError} previewRejected={previewRejected} onSubmit={submitEditor} onValidate={validateDraft} onRefreshConflict={refreshAfterConflict}/>}
    </Drawer>
    <Modal title={(secretKey?secretKey.name+' · ':'')+'密钥'} open={!!secretKey} onCancel={closeSecret} footer={<Button type="primary" onClick={closeSecret}>完成</Button>} destroyOnHidden width={560}>
      {issued?<SecretPanel secret={issued}/>
        :reveal.isPending?<Skeleton active paragraph={{rows:3}}/>
        :unavailable
          ?<Alert type="warning" showIcon title="这个 Key 的密钥找不回来了" description="它签发时还没有保存密钥。轮换会生成一个新密钥（旧密钥立即失效），限额、来源范围和历史记录都不变。" action={<Button danger loading={rotate.isPending} onClick={()=>secretKey&&rotate.mutate(secretKey.id)}>轮换密钥</Button>}/>
          :reveal.data?<SecretPanel secret={reveal.data.secret}/>
          :<Alert type="error" showIcon title="读取密钥失败" description={reveal.error?.message}/>}
    </Modal>
  </>;
}

// 详情：概览 / 来源 / 模型 / 最近请求。来源与模型都只读，改动统一走「编辑」。
function KeyDetail({detail,sources,sourcesError,catalog,rotateLoading,onSecret,onRotate,onEdit}:{detail:DownstreamKey;sources?:KeySources;sourcesError:string;catalog?:ModelCatalog;rotateLoading:boolean;onSecret:()=>void;onRotate:()=>void;onEdit:()=>void}){
  // 对象身份要稳定：来源树按这个窗口重算「哪些 Key 被排除」，每次渲染都换新对象会
  // 让整棵树的判定白算一遍。
  const rate=useMemo(()=>({minRate:detail.minRate,maxRate:detail.maxRate}),[detail.minRate,detail.maxRate]);
  const tabs=[
    {key:'overview',label:'概览',children:<>
      <Descriptions size="small" column={2} bordered items={[
        {key:'prefix',label:'前缀',children:<span className="token-secret-hint">{detail.prefix}…</span>},
        {key:'status',label:'状态',children:<KeyStatusTag row={detail}/>},
        {key:'created',label:'创建时间',children:formatTime(detail.createdAt)},
        {key:'expires',label:'到期时间',children:detail.expiresAt?formatTime(detail.expiresAt):'无到期'},
        {key:'lastUsed',label:'最近使用',children:<Tooltip title={detail.lastUsedAt?formatTime(detail.lastUsedAt):''}>{detail.lastUsedAt?relativeTime(detail.lastUsedAt):'从未使用'}</Tooltip>},
        {key:'strategy',label:'调度策略',children:strategies.find(item=>item.value===detail.strategy)?.label||'跟随路由'},
        {key:'rate',label:'实际倍率范围',children:`${detail.minRate??'不限'} ～ ${detail.maxRate??'不限'}`},
        {key:'rpm',label:'每分钟请求上限',children:limitText(detail.maxRpm)},
        {key:'inflight',label:'最大并发',children:limitText(detail.maxInflight)},
        {key:'budget',label:'终身消费额度',children:detail.budgetMicro==null?'不限':detail.budgetMicro===0?'0（拒绝任何消费）':money(detail.budgetMicro)},
        {key:'request',label:'单请求费用上限',children:detail.maxRequestMicro==null?'不限':money(detail.maxRequestMicro)},
        {key:'used',label:'已用 / 请求数',children:<span>{money(detail.usedMicro)} · {detail.requestCount} 次请求</span>,span:2},
        {key:'models',label:'模型范围',children:detail.modelsSummary||summarizeScope(scopeOf(detail),detail.models),span:2},
      ]}/>
      <Space style={{marginTop:16}} wrap>
        <Button type="primary" onClick={onSecret}>查看密钥</Button>
        <Button onClick={onEdit}>编辑</Button>
        <Popconfirm title={'轮换 '+detail.name+' 的密钥？'} description="旧密钥立即失效，限额、来源范围和历史记录不变；下游需要换成新密钥。" okText="轮换" cancelText="取消" onConfirm={onRotate}><Button danger loading={rotateLoading}>轮换密钥</Button></Popconfirm>
      </Space>
      <Alert style={{marginTop:16}} type="info" title="说明" description="启用/停用与删除只影响本系统；删除采用保留历史的软删除。完整密钥保存在本机并加密，可随时再次查看；轮换后旧密钥立即失效。"/>
    </>},
    {key:'sources',label:'来源',children:<>
      <Typography.Paragraph type="secondary" style={{marginTop:0}}>站点级授权包含该站点下所有账号（含以后新增）；账号级授权包含该账号下所有上游 Key。停用项显示为「停用」，重新启用后立即恢复；被排除的原因（停用、缺少密钥、倍率不在窗口内）直接写在树上。</Typography.Paragraph>
      {sourcesError?<Alert type="error" showIcon title="来源树加载失败" description={sourcesError}/>:<SourceTreeView sources={sources} selection={selectionOf(detail)} rate={rate}/>}
    </>},
    {key:'models',label:'模型',children:<KeyModels row={detail} catalog={catalog}/>},
    {key:'requests',label:'最近请求',children:<RecentRequests keyId={detail.id}/>},
  ];
  return <Tabs items={tabs}/>;
}

// 模型标签页：按需请求一次 preview；接口不可用时退回本地按目录快照估算，并说明来源。
function KeyModels({row,catalog}:{row:DownstreamKey;catalog?:ModelCatalog}){
  const selection=selectionOf(row);
  const scope=scopeOf(row);
  const preview=useQuery({
    queryKey:['key-preview',row.id,row.version??0,JSON.stringify(selection),scope.mode,(scope.allow??[]).join('|'),(scope.exclude??[]).join('|'),row.minRate??'',row.maxRate??''],
    queryFn:()=>api<KeyPreview>('/downstream-keys/preview',{method:'POST',body:JSON.stringify({...selection,scope,minRate:row.minRate??null,maxRate:row.maxRate??null})}),
    retry:false,
  });
  const local=catalog?evaluateCatalog(catalog,selection,scope,{minRate:row.minRate??null,maxRate:row.maxRate??null}):null;
  const visible=preview.data?preview.data.visible.map(model=>model.name):(local?.visible.map(model=>model.name)??[]);
  const hidden=preview.data?preview.data.hidden.map(model=>({name:model.name,reason:model.reason})):(local?.hidden.map(model=>({name:model.name,reason:model.reason}))??[]);
  const count=row.visibleModelCount??visible.length;
  return <Space orientation="vertical" size={14} style={{width:'100%'}}>
    <div>
      <strong>可见模型 {count} 个</strong>
      <div className="muted">{row.modelsSummary||summarizeScope(scope,row.models)}</div>
    </div>
    {preview.error&&<Alert type="warning" showIcon title="服务端预览暂不可用，下面是本地估算" description={preview.error.message}/>}
    {!preview.data&&!local&&<Alert type="info" showIcon title="模型目录不可用" description="既没有拿到服务端预览，也没有模型目录快照，只能显示服务端汇总的数量。"/>}
    <div>
      <strong>可见名单</strong>
      <div className="model-tags">{visible.length===0?<span className="muted">当前没有可见模型</span>:visible.map(name=><Tag key={name} color="geekblue">{name}</Tag>)}</div>
    </div>
    <div>
      <strong>不可见原因</strong>
      <div className="model-tags">{hidden.length===0?<span className="muted">没有额外被排除的模型</span>:hidden.map(model=><Tag key={model.name}>{model.name}<span className="muted"> {previewReasonText(model.reason)}</span></Tag>)}</div>
    </div>
    <div className="muted">与来源范围取交集：请求模型必须在这里，且所选来源要能提供该模型。隐藏原因按固定原因码给出（key_disabled、model_disallowed、source_not_allowed、rate_out_of_range 等）。</div>
  </Space>;
}

function RecentRequests({keyId}:{keyId:number}){
  const logs=useQuery({queryKey:['requests','key',keyId],queryFn:()=>api<RequestPage>('/requests?keyId='+keyId+'&pageSize=10'),retry:false});
  if(logs.error)return <Alert type="error" showIcon title="最近请求加载失败" description={logs.error.message}/>;
  return <Table<ProxyRequest> size="small" rowKey="id" loading={logs.isPending} dataSource={logs.data?.items} pagination={false} locale={{emptyText:<Empty description="这个 Key 还没有请求"/>}} columns={[
    {title:'开始时间',width:170,render:(_,row)=><span className="muted">{formatTime(row.startedAt)}</span>},
    {title:'模型',render:(_,row)=><span className="model-id">{row.model}</span>},
    {title:'结果',width:180,render:(_,row)=>{const info=statusInfo(row.status);return <span><Tag color={info.color}>{info.label}</Tag>{row.status!=='succeeded'&&<span className="muted">HTTP {row.httpStatus||'—'}{row.errorCode?' · '+reasonText(row.errorCode):''}</span>}</span>;}},
    {title:'耗时',width:100,render:(_,row)=><span className="key-last-used">{formatDuration(row.durationMs)}</span>},
  ]}/>;
}

// 签发 / 编辑共用一张表单：基本信息 → 来源 → 模型范围。来源与模型范围不用 Form 字段，
// 而是各自的状态对象（它们是结构化值，用 Form.Item 包一层只会让校验更难写清楚）。
type EditorProps={
  seed:EditorSeed;
  editing:DownstreamKey|null;
  sources?:KeySources;
  sourcesLoading:boolean;
  sourcesError:string;
  catalog?:ModelCatalog;
  catalogLoading:boolean;
  catalogError?:string;
  fallbackNames:string[];
  conflict:boolean;
  saving:boolean;
  serverPreview:KeyPreview|null;
  previewLoading:boolean;
  previewError:string;
  previewRejected:boolean;
  onSubmit:(values:EditorValues,source:SourceSelection,scope:ModelScope)=>void;
  onValidate:(source:SourceSelection,scope:ModelScope,minRate:number|null,maxRate:number|null)=>void;
  onRefreshConflict:()=>void;
};

function KeyEditor({seed,editing,sources,sourcesLoading,sourcesError,catalog,catalogLoading,catalogError,fallbackNames,conflict,saving,serverPreview,previewLoading,previewError,previewRejected,onSubmit,onValidate,onRefreshConflict}:EditorProps){
  const [form]=Form.useForm<EditorValues>();
  const [source,setSource]=useState<SourceSelection>(seed.source);
  const [scope,setScope]=useState<ModelScope>(seed.scope);
  // 倍率窗口是表单字段，Form.Item 自己重渲染不会带动这里；用 useWatch 订阅后本地
  // 预览才会跟着倍率范围重算，和提交给服务端 preview 的值保持一致。useWatch 首帧
  // 还没读到表单（undefined），这时用种子值；清空输入框得到的 null 原样保留。
  const watchedMin=Form.useWatch('minRate',form);
  const watchedMax=Form.useWatch('maxRate',form);
  const minRate=watchedMin===undefined?(seed.values.minRate??null):watchedMin;
  const maxRate=watchedMax===undefined?(seed.values.maxRate??null):watchedMax;
  // 来源树按这个窗口判定「哪些 Key 会被排除」；对象身份稳定，改别的字段不必重算全树。
  const rate=useMemo(()=>({minRate,maxRate}),[minRate,maxRate]);
  return <Form form={form} layout="vertical" initialValues={seed.values} onFinish={values=>onSubmit(values,source,scope)}>
    {conflict&&<Alert type="error" showIcon title="这个 Key 已被别人修改" description="保存被服务端拒绝（409）。点「重新拉取」会把列表里的最新策略载入这张表单，请核对后再次保存；在此之前提交按钮保持禁用。" action={<Button size="small" onClick={onRefreshConflict}>重新拉取</Button>}/>}
    {editing&&<Alert type="info" showIcon title={'编辑只改策略，不动密钥与历史：'+editing.name} description={'当前版本 v'+(editing.version??0)+'。保存会带上这个版本号；期间若有人改过，服务端会拒绝（409）。'}/>}
    <section className="key-form-section">
      <h3>1 · 基本信息</h3>
      <Form.Item label="项目 / 工具名称" name="name" rules={[{required:true},{max:200}]}><Input placeholder="例如 Claude Code 工作项目"/></Form.Item>
      <div className="form-two">
        <Form.Item label="每分钟请求上限（RPM）" name="maxRpm" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={100000} precision={0}/></Form.Item>
        <Form.Item label="最大并发" name="maxInflight" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={1000} precision={0}/></Form.Item>
      </div>
      <div className="form-two">
        <Form.Item label="终身消费额度（记账单位）" name="budget" extra="预算 0 表示拒绝任何消费，不是不限；留空才是不限"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item>
        <Form.Item label="单请求费用上限（含尝试）" name="requestBudget" extra="填 0 会让每个请求都超限被拒；留空才是不限"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item>
      </div>
      <div className="form-two">
        <Form.Item label="到期时间（含时区，选填）" name="expiresAt"><Input placeholder={TIME_PLACEHOLDER+'（'+businessZoneSuffix()+'）'}/></Form.Item>
        <Form.Item label="调度策略" name="strategy"><Select options={[{value:'',label:'跟随路由'},...strategies]}/></Form.Item>
      </div>
      <div className="form-two">
        <Form.Item label="实际倍率下限" name="minRate" extra="留空不限；按「24 小时内的日志倍率 → 快照倍率 → 实际倍率」比较，三者都未知按超范围处理"><InputNumber min={0} max={100000}/></Form.Item>
        <Form.Item label="实际倍率上限" name="maxRate" extra="留空不限；按「24 小时内的日志倍率 → 快照倍率 → 实际倍率」比较，三者都未知按超范围处理"><InputNumber min={0} max={100000}/></Form.Item>
      </div>
    </section>
    <section className="key-form-section">
      <h3>2 · 来源（站点 / 账号 / 上游 Key）</h3>
      {/* 倍率窗口在第 1 节，但它决定这里哪些来源真的会被选中：把草稿的上下限一起传下去，
          被排除的站点 / 账号 / Key 才能在树上写出原因，而不是等保存后才发现没有候选。 */}
      <SourceTreePicker sources={sources} loading={sourcesLoading} error={sourcesError} value={source} onChange={setSource} rate={rate}/>
    </section>
    <section className="key-form-section">
      <h3>3 · 模型范围</h3>
      <ModelScopeEditor catalog={catalog} catalogLoading={catalogLoading} catalogError={catalogError} fallbackNames={fallbackNames} selection={source} value={scope} onChange={setScope} minRate={minRate} maxRate={maxRate} serverPreview={serverPreview} previewLoading={previewLoading} previewError={previewError} previewRejected={previewRejected} onValidate={()=>onValidate(source,scope,form.getFieldValue('minRate')??null,form.getFieldValue('maxRate')??null)}/>
    </section>
    <Alert type="warning" title="费用以上游实报为准" description="图片、音频、文件等输入媒体会原样转发给上游，是否支持由上游决定；要求图片或音频输出的请求暂不支持，付费服务端工具需要单独开启。费用在补账后按上游实报结算。"/>
    <Button block type="primary" htmlType="submit" loading={saving} disabled={conflict} style={{marginTop:20}}>{editing?'保存修改':'签发 Key'}</Button>
  </Form>;
}
