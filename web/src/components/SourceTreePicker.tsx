import {useMemo,useState} from 'react';
import {Alert,Button,Empty,Input,Skeleton,Space,Tag,Tree,Typography} from 'antd';
import type {TreeDataNode,TreeProps} from 'antd';
import type {KeySources} from '../api';
import {checkedToSelection,emptySelection,expandSelection,filterSourceTree,indexSources,selectionHasSource,selectionIncludes,selectionKeys,sourceCoverage,sourceKey,summaryChips,tokenUsable,type SourceIndex,type SourceSelection} from '../source-tree';

// 来源选择器：站点 / 账号 / 上游 Key 三级可勾选树。
// 关键语义（也是这个组件存在的理由）：勾父级只落库父级 ID —— 勾站点表示「这个站点下
// 的所有账号，含以后新增的」，而不是把今天的子 Key 逐个钉死。树是级联勾选的（点父级
// 会连子级一起亮），落库前由 checkedToSelection 把整块勾中的父级折叠回去。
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
  // 三项列表是「同时满足」：勾了站点再勾别的站点下的账号，两边会互相排除。
  const impossible = useMemo(()=>selectionHasSource(selection,index)===false,[selection,index]);
  const update = (next: SourceSelection) => onChange?.(next);
  // 级联勾选会把父级和全部子级一起报上来，折叠回「真正被整块授权的父级」。
  const onCheck: TreeProps['onCheck'] = keys => update(checkedToSelection(Array.isArray(keys) ? keys : keys.checked,index));
  const selectAll = () => update({siteIds:index.sites.map(site=>site.id),accountIds:[],tokenIds:[]});
  const clear = () => update(emptySelection);
  const pin = () => update(expandSelection(selection,index));
  const parentCount = selection.siteIds.length + selection.accountIds.length;
  return <div className="source-picker">
    <div className="source-picker-toolbar">
      <Input allowClear size="small" placeholder="按站点 / 账号 / Key 名称过滤" value={query} onChange={e=>setQuery(e.target.value)} style={{maxWidth:260}}/>
      <Space size={6} wrap>
        <Button size="small" onClick={selectAll} disabled={disabled || index.sites.length===0}>全选站点</Button>
        <Button size="small" onClick={clear} disabled={disabled || checkedKeys.length===0}>清空</Button>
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
    {!error && !loading && index.sites.length>0 && <div className="source-chips">
      {chips.length===0
        ? <Typography.Text type="secondary">未限制来源：所有启用中的上游 Key 都可以承载这些模型</Typography.Text>
        : chips.map(chip=><Tag key={chip.key} color={chip.disabled ? 'warning' : chip.kind==='site' ? 'cyan' : chip.kind==='account' ? 'purple' : 'blue'}>
            {chip.text}<span className="muted"> {chip.detail}</span>
          </Tag>)}
    </div>}
    {!error && impossible && <Alert type="error" showIcon title="这些来源互相排除，请求时一个都用不上" description="站点 / 账号 / 上游 Key 三层是「同时满足」的关系（取交集）。跨分支勾选（比如站点 A + 站点 B 下的账号）会互相排除，请改成同一分支内的选择。"/>}
    {!error && coverage.disabled>0 && <Alert type="warning" showIcon title={'选中的来源里有 '+coverage.disabled+' 项已停用或缺少密钥'} description="它们仍保留在授权范围内（重新启用后立即恢复），但请求时会被跳过。"/>}
    <Typography.Text type="secondary" className="source-picker-hint">勾站点 = 该站点下所有账号（含以后新增）；勾账号 = 该账号下所有上游 Key；勾单个 Key = 只授权这一个。停用项仍可勾选，只是当前不会承载请求。</Typography.Text>
  </div>;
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
