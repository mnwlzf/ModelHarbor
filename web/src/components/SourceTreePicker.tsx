import {useMemo,useState} from 'react';
import {Alert,Button,Empty,Input,Select,Skeleton,Space,Tag,Typography,Tree} from 'antd';
import type {TreeDataNode,TreeProps} from 'antd';
import type {KeySources,SourceRules} from '../api';
import {checkedToSelection,emptySelection,emptyRules,expandSelection,filterSourceTree,indexSources,ruleHits,rulesOf,selectionHasSource,selectionIncludes,selectionKeys,sourceCoverage,sourceKey,summaryChips,tokenUsable,type SourceIndex,type SourceSelection} from '../source-tree';

// 来源选择器：站点 / 账号 / 上游 Key 三级可勾选树 + 名字规则。
// 关键语义（也是这个组件存在的理由）：
//   1. 勾父级只落库父级 ID —— 勾站点表示「这个站点下的所有账号，含以后新增的」；
//   2. 三级之间取并集 —— 勾中的每个节点是一个独立分支，跨分支勾选两边都生效；
//   3. 名字规则命中即授权 —— 之后新建的站点/账号/Key 不用再来勾一次。
type PickerProps = {
  sources?: KeySources;
  loading?: boolean;
  error?: string;
  disabled?: boolean;
  value?: SourceSelection;
  onChange?: (next: SourceSelection) => void;
};

export default function SourceTreePicker({sources,loading,error,disabled,value,onChange}:PickerProps){
  const index = useMemo(()=>indexSources(sources),[sources]);
  const selection = value ?? emptySelection;
  const [query,setQuery] = useState('');
  const [expanded,setExpanded] = useState<string[] | null>(null);
  const filtering = query.trim().length > 0;
  const filtered = useMemo(()=>filterSourceTree(index.sites,query),[index,query]);
  const treeData = useMemo(()=>buildTree(filtered.sites,index,selection,false),[filtered,index,selection]);
  const checkedKeys = useMemo(()=>selectionKeys(selection),[selection]);
  const defaultExpanded = useMemo(()=>allParentKeys(index),[index]);
  const chips = useMemo(()=>summaryChips(selection,index),[selection,index]);
  const coverage = useMemo(()=>sourceCoverage(selection,index),[selection,index]);
  const hits = useMemo(()=>ruleHits(selection,index),[selection,index]);
  // 并集语义下不存在「互相排除」的组合；只在勾中的东西一个都不存在时提醒。
  const dead = useMemo(()=>selectionHasSource(selection,index)===false,[selection,index]);
  const rules = rulesOf(selection);
  const update = (next: SourceSelection) => onChange?.(next);
  const updateRules = (patch: Partial<SourceRules>) => update({...selection,rules:{...rules,...patch}});
  // 级联勾选会把父级和全部子级一起报上来，折叠回「真正被整块授权的父级」。规则不受影响。
  const onCheck: TreeProps['onCheck'] = keys => update({...checkedToSelection(Array.isArray(keys) ? keys : keys.checked,index),rules});
  const selectAll = () => update({...emptySelection,rules});
  const clear = () => update({...emptySelection,rules:emptyRules});
  const pin = () => update(expandSelection(selection,index));
  const parentCount = selection.siteIds.length + selection.accountIds.length;
  return <div className="source-picker">
    <div className="source-picker-toolbar">
      <Input allowClear size="small" placeholder="按站点 / 账号 / Key 名称过滤" value={query} onChange={e=>setQuery(e.target.value)} style={{maxWidth:260}}/>
      <Space size={6} wrap>
        <Button size="small" onClick={selectAll} disabled={disabled || index.sites.length===0}>全选站点</Button>
        <Button size="small" onClick={clear} disabled={disabled || (checkedKeys.length===0 && hits.length===0)}>清空</Button>
        <Button size="small" onClick={pin} disabled={disabled || parentCount===0} title="把选中的站点/账号换成它们此刻的全部上游 Key，之后新增的 Key 不再自动包含">展开为显式列表</Button>
      </Space>
    </div>
    {error
      ? <Alert type="error" showIcon title="来源列表加载失败" description={error}/>
      : loading
        ? <Skeleton active paragraph={{rows:3}}/>
        : index.sites.length===0
          ? <Empty description="还没有可用的上游来源，先到「站点与账号」添加站点与 Key"/>
          : <div className="source-picker-tree">
              <Tree checkable blockNode selectable={false} disabled={disabled} treeData={treeData} checkedKeys={checkedKeys} onCheck={onCheck} expandedKeys={filtering ? filtered.expandedKeys : (expanded ?? defaultExpanded)} onExpand={keys=>setExpanded(keys.map(String))}/>
            </div>}
    {!error && !loading && index.sites.length>0 && <div className="source-rules">
      <Typography.Text type="secondary">名字规则（可选）：命中即授权。与模型规则同一套语法（精确 / <code>*?</code> 通配 / <code>re:</code> 正则），新出现的站点/账号/Key 自动进来，不用再勾一次。</Typography.Text>
      <Space orientation="vertical" size={6} style={{width:'100%',marginTop:6}}>
        <RuleRow label="站点名" disabled={disabled} rules={rules.site ?? []} hits={hits.filter(hit=>hit.kind==='site')} onChange={site=>updateRules({site})}/>
        <RuleRow label="账号名" disabled={disabled} rules={rules.account ?? []} hits={hits.filter(hit=>hit.kind==='account')} onChange={account=>updateRules({account})}/>
        <RuleRow label="Key 名" disabled={disabled} rules={rules.token ?? []} hits={hits.filter(hit=>hit.kind==='token')} onChange={token=>updateRules({token})}/>
      </Space>
    </div>}
    {!error && chips.length===0 && !loading && index.sites.length>0 && <div className="source-chips">
      <Typography.Text type="secondary">未限制来源：所有启用中的上游 Key 都可以承载这些模型</Typography.Text>
    </div>}
    {!error && chips.length>0 && <div className="source-chips">
      {chips.map(chip=><Tag key={chip.key} color={chip.kind==='rule' ? (chip.disabled ? 'default' : 'gold') : chip.disabled ? 'warning' : chip.kind==='site' ? 'cyan' : chip.kind==='account' ? 'purple' : 'blue'}>
        {chip.text}<span className="muted"> {chip.detail}</span>
      </Tag>)}
    </div>}
    {!error && dead && <Alert type="warning" showIcon title="勾中的来源目前一个都不存在" description="可能是站点/账号/Key 已被删除。并集语义下不会互相排除，但这样保存后请求时没有候选；请重新选择或改用名字规则。"/>}
    {!error && coverage.disabled>0 && <Alert type="warning" showIcon title={'选中的来源里有 '+coverage.disabled+' 项已停用或缺少密钥'} description="它们仍保留在授权范围内（重新启用后立即恢复），但请求时会被跳过。"/>}
    <Typography.Text type="secondary" className="source-picker-hint">勾站点 = 该站点下所有账号（含以后新增）；勾账号 = 该账号下所有上游 Key；勾单个 Key = 只授权这一个。<b>三级之间取并集</b>：跨站点勾选不会互相排除。停用项仍可勾选，只是当前不会承载请求。</Typography.Text>
  </div>;
}

// 一条规则行：标签 + tag 输入 + 每条规则当前命中多少。
function RuleRow({label,disabled,rules,hits,onChange}:{label:string;disabled?:boolean;rules:string[];hits:{rule:string;names:string[]}[];onChange:(next:string[])=>void}){
  return <Space size={8} align="start" style={{width:'100%'}}>
    <span className="muted" style={{width:52,display:'inline-block',lineHeight:'24px'}}>{label}</span>
    <div style={{flex:1}}>
      <Select mode="tags" allowClear size="small" disabled={disabled} value={rules} onChange={onChange} placeholder="例如 ds-*、re:^sub-、站点二" tokenSeparators={[',',' ']} style={{width:'100%'}}/>
      {hits.length>0 && <div className="source-rule-hits">{hits.map(hit=><Tag key={hit.rule} color={hit.names.length===0 ? 'default' : 'gold'}>
        {hit.rule}<span className="muted"> 命中 {hit.names.length}{hit.names.length>0 && hit.names.length<=3 ? '：'+hit.names.join('、') : ''}</span>
      </Tag>)}</div>}
    </div>
  </Space>;
}

// 只读视图：详情抽屉的「来源」标签页。显示整棵树，并标出哪些节点被授权、哪些已停用。
export function SourceTreeView({sources,selection}:{sources?:KeySources;selection:SourceSelection}){
  const index = useMemo(()=>indexSources(sources),[sources]);
  const [expanded,setExpanded] = useState<string[] | null>(null);
  const treeData = useMemo(()=>buildTree(index.sites,index,selection,true),[index,selection]);
  const defaultExpanded = useMemo(()=>allParentKeys(index),[index]);
  if(index.sites.length===0)return <Empty description="没有可用的来源信息（来源树接口未提供）"/>;
  return <Tree blockNode selectable={false} showLine treeData={treeData} expandedKeys={expanded ?? defaultExpanded} onExpand={keys=>setExpanded(keys.map(String))}/>;
}

function allParentKeys(index: SourceIndex): string[] {
  const keys:string[] = [];
  for (const site of index.sites) {
    keys.push(sourceKey('site',site.id));
    for (const account of site.accounts ?? []) keys.push(sourceKey('account',account.id));
  }
  return keys;
}

// 标题里要同时表达：名字、停用/无密钥、下游能看到的模型数、是否已被父级授权。
function buildTree(sites: KeySources['sites'],index: SourceIndex,selection: SourceSelection,readonly: boolean): TreeDataNode[] {
  return sites.map(site => {
    const accounts = site.accounts ?? [];
    const tokens = accounts.reduce((sum,account)=>sum+(account.tokens?.length ?? 0),0);
    const siteSelected = selectionIncludes(selection,index,'site',site.id);
    return {
      key: sourceKey('site',site.id),
      title: <NodeTitle name={site.name} note={accounts.length+' 账号 / '+tokens+' Key'} site={site} selected={siteSelected} readonly={readonly} disabled={!site.enabled}/>,
      children: accounts.map(account => {
        const accountTokens = account.tokens ?? [];
        const accountSelected = selectionIncludes(selection,index,'account',account.id);
        return {
          key: sourceKey('account',account.id),
          title: <NodeTitle name={account.name} note={accountTokens.length+' Key'} selected={accountSelected} readonly={readonly} disabled={!account.enabled}/>,
          children: accountTokens.map(token => ({
            key: sourceKey('token',token.id),
            isLeaf: true,
            title: <NodeTitle name={token.name} note={tokenNote(token)} selected={selectionIncludes(selection,index,'token',token.id)} readonly={readonly} disabled={!tokenUsable(token)}/>,
          })),
        };
      }),
    };
  });
}

const tokenNote = (token:{models?:number;availableModels?:number}) => token.models==null ? '' : token.models+' 模型'+(token.availableModels!=null?' / 可用 '+token.availableModels:'');

type NodeTitleProps = {name:string;note:string;site?:{platform?:string};selected:boolean;readonly:boolean;disabled:boolean};

function NodeTitle({name,note,site,selected,readonly,disabled}:NodeTitleProps){
  return <span className={'source-tree-title'+(disabled?' is-disabled':'')}>
    <span>{name}</span>
    {site?.platform && <Tag>{site.platform}</Tag>}
    {disabled && <Tag color="default">停用</Tag>}
    {note && <span className="muted">{note}</span>}
    {readonly && selected && <Tag color="green">已授权</Tag>}
  </span>;
}
