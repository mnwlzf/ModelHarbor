import {useMemo,useState} from 'react';
import {Alert,Button,Card,Empty,Flex,Input,List,Segmented,Skeleton,Space,Tag,Tooltip,Tree,Typography} from 'antd';
import type {TreeDataNode,TreeProps} from 'antd';
import type {KeySources,KeySourceToken} from '../api';
import {rateLimitText} from '../log-view';
import {addTokenGrants,blockedSources,checkedToSelection,emptyRules,emptySelection,expandSelection,filterSourceTree,filteredTokenIds,grantGroups,grantOriginWith,indexSources,rateWindowActive,ruleHits,rulesOf,selectionHasSource,selectionKeys,selectionSets,sourceCoverage,sourceKey,sourceTotals,subtreeBlocks,subtreeGrant,summarizeBlocks,tokenAvailability,type GrantGroup,type GrantOrigin,type RateWindow,type SourceBlock,type SourceBlockedRow,type SourceFilterMode,type SourceIndex,type SourceKind,type SourceSelection} from '../source-tree';
import SourceRulesEditor from './SourceRulesEditor';

// 来源选择器：站点 / 账号 / 上游 Key 三级可勾选树 + 名字规则。
// 关键语义（也是这个组件存在的理由）：
//   1. 勾父级只落库父级 ID —— 勾站点表示「这个站点下的所有账号，含以后新增的」；
//   2. 三级之间取并集 —— 勾中的每个节点是一个独立分支，跨分支勾选两边都生效；
//   3. 名字规则命中即授权 —— 之后新建的站点/账号/Key 不用再来勾一次。
//
// 规模：站点、账号、Key 都可能上千，所以这里做了三件事：
//   · 树是虚拟滚动的，DOM 里只有可见的几十行；行高固定，超长名字省略。
//   · 节点标题用 titleRender 现算，treeData 只是纯数据，勾选变化不会重建整棵树。
//   · 默认展开程度随规模自适应（少的时候全展开，多的时候只到站点级），
//     配合搜索与「全部 / 仅可用 / 仅被排除 / 仅已选」筛选在大树里定位。
//
// 「被排除」不再是一个看不见的状态：站点 / 账号 / Key 停用、缺少凭证、倍率不在窗口内，
// 都在树上直接写出原因（rate 来自第 1 节的倍率窗口），并在树下方汇总成告警。
type PickerProps = {
  sources?: KeySources;
  loading?: boolean;
  error?: string;
  disabled?: boolean;
  value?: SourceSelection;
  onChange?: (next: SourceSelection) => void;
  // 草稿里的实际倍率窗口：设了窗口时，倍率未知或超范围的 Key 会被排除，原因写在树上。
  rate?: RateWindow;
};

const ROW_HEIGHT = 28;
const TREE_HEIGHT = 336;
// 来源不多时默认全展开（展开就是方便）；超过这个量级默认只到站点级，避免一打开就是几千行。
const AUTO_EXPAND_TOKENS = 120;
const AUTO_EXPAND_PARENTS = 60;
const GRANT_GROUPS_PREVIEW = 6;
const GRANT_ITEMS_PREVIEW = 6;
// 一把 Key 最多同时在树上写两条原因；再多的收进「+N」，接悬浮说明。
const NODE_BLOCKS_PREVIEW = 2;

type SourceNodeInfo = {kind:SourceKind;id:number;name:string;note:string;platform?:string;disabledText?:string};
type SourceTreeNode = TreeDataNode & {source:SourceNodeInfo};

export default function SourceTreePicker({sources,loading,error,disabled,value,onChange,rate}:PickerProps){
  const index = useMemo(()=>indexSources(sources),[sources]);
  const selection = value ?? emptySelection;
  const coverage = useMemo(()=>sourceCoverage(selection,index),[selection,index]);
  const hits = useMemo(()=>ruleHits(selection,index),[selection,index]);
  const groups = useMemo(()=>grantGroups(selection,index,rate),[selection,index,rate]);
  // 并集语义下不存在「互相排除」的组合；只在勾中的东西一个都不存在时提醒。
  const dead = useMemo(()=>selectionHasSource(selection,index)===false,[selection,index]);
  // 授权范围内现在承载不了请求的来源：停用 / 缺密钥 / 倍率不符都算，逐条写原因。
  const blocked = useMemo(()=>blockedSources(index,selection,rate),[index,selection,rate]);
  const rules = rulesOf(selection);
  const update = (next: SourceSelection) => onChange?.(next);
  const parentCount = selection.siteIds.length + selection.accountIds.length;
  const ruleCount = (rules.site?.length ?? 0) + (rules.account?.length ?? 0) + (rules.token?.length ?? 0);
  // 三个 ID 列表都空且没有规则 = 不限来源：此时「范围」就是整棵树，告警要照实说。
  const unrestricted = parentCount + selection.tokenIds.length===0 && ruleCount===0;
  return <Flex vertical gap={10} className="source-picker">
    {error
      ? <Alert type="error" showIcon title="来源列表加载失败" description={error}/>
      : loading
        ? <Skeleton active paragraph={{rows:3}}/>
        : index.sites.length===0
          ? <Empty description="还没有可用的上游来源，先到「站点与账号」添加站点与 Key"/>
          : <>
            <SourceBrowser index={index} selection={selection} readonly={false} disabled={disabled} rate={rate} onChange={update}/>
            <BlockedAlert rows={blocked} rate={rate} unrestricted={unrestricted}/>
            <GrantList groups={groups} coverage={coverage} unrestricted={unrestricted} readonly={false} onRemove={group=>update(group.remove(selection))}/>
            <SourceRulesEditor rules={rules} hits={hits} disabled={disabled} onChange={next=>update({...selection,rules:next})}/>
          </>}
    {!error && dead && <Alert type="warning" showIcon title="勾中的来源目前一个都不存在" description="可能是站点/账号/Key 已被删除。并集语义下不会互相排除，但这样保存后请求时没有候选；请重新选择或改用名字规则。"/>}
    <Typography.Text type="secondary" className="source-picker-hint">勾站点 = 该站点下所有账号（含以后新增）；勾账号 = 该账号下所有上游 Key；勾单个 Key = 只授权这一个。<b>三级之间取并集</b>：跨站点勾选不会互相排除。停用项仍可勾选，只是当前不会承载请求；被排除的原因直接写在树上。</Typography.Text>
  </Flex>;
}

// 只读视图：详情抽屉的「来源」标签页。显示整棵树，并标出哪些节点被授权、哪些已停用或
// 因倍率窗口被排除（rate 取这把 Key 保存的上下限）。
export function SourceTreeView({sources,selection,rate}:{sources?:KeySources;selection:SourceSelection;rate?:RateWindow}){
  const index = useMemo(()=>indexSources(sources),[sources]);
  const coverage = useMemo(()=>sourceCoverage(selection,index),[selection,index]);
  const groups = useMemo(()=>grantGroups(selection,index,rate),[selection,index,rate]);
  const blocked = useMemo(()=>blockedSources(index,selection,rate),[index,selection,rate]);
  const rules = rulesOf(selection);
  const ruleCount = (rules.site?.length ?? 0) + (rules.account?.length ?? 0) + (rules.token?.length ?? 0);
  const idCount = selection.siteIds.length+selection.accountIds.length+selection.tokenIds.length;
  const unrestricted = idCount===0 && ruleCount===0;
  if(index.sites.length===0)return <Empty description="没有可用的来源信息（来源树接口未提供）"/>;
  return <Flex vertical gap={10} className="source-picker is-readonly">
    <SourceBrowser index={index} selection={selection} readonly rate={rate} onChange={()=>{}}/>
    <BlockedAlert rows={blocked} rate={rate} unrestricted={unrestricted}/>
    <GrantList groups={groups} coverage={coverage} unrestricted={unrestricted} readonly onRemove={()=>{}}/>
  </Flex>;
}

// 树 + 工具栏：搜索、筛选、展开控制与批量操作。签发（可勾选）与详情（只读）共用。
function SourceBrowser({index,selection,readonly,disabled,rate,onChange}:{index:SourceIndex;selection:SourceSelection;readonly:boolean;disabled?:boolean;rate?:RateWindow;onChange:(next:SourceSelection)=>void}){
  const sets = useMemo(()=>selectionSets(selection),[selection]);
  const totals = useMemo(()=>sourceTotals(index),[index]);
  // 整棵树的排除统计：工具栏要能说清「这里面有多少把 Key 现在用不了」，不必先勾选。
  // 按 Key 计（一把 Key 同时踩两条原因也只算一个），与告警里的原因计数分开。
  const treeBlocked = useMemo(()=>blockedSources(index,emptySelection,rate),[index,rate]);
  const blockedCount = treeBlocked.length;
  const [query,setQuery] = useState('');
  const [mode,setMode] = useState<SourceFilterMode>('all');
  // 展开状态按「筛选条件」记：条件一变就回到自动展开，而不是沿用上一棵树的展开。
  const [expandState,setExpandState] = useState<{scope:string;keys:string[]|null}>({scope:'',keys:null});
  const scopeKey = mode + '|' + query.trim().toLowerCase();
  const filtered = useMemo(()=>filterSourceTree(index.sites,query,{mode,index,selection,rate}),[index,query,mode,selection,rate]);
  const treeData = useMemo(()=>buildTreeData(filtered.sites),[filtered.sites]);
  const checkedKeys = useMemo(()=>selectionKeys(selection),[selection]);
  const filtering = query.trim()!=='' || mode!=='all';
  const defaultExpanded = useMemo(()=>totals.tokens<=AUTO_EXPAND_TOKENS && totals.sites+totals.accounts<=AUTO_EXPAND_PARENTS ? allParentKeys(index.sites) : [],[index.sites,totals]);
  const expandedKeys = expandState.scope===scopeKey && expandState.keys ? expandState.keys : (filtering ? filtered.expandedKeys : defaultExpanded);
  const expandedSet = useMemo(()=>new Set(expandedKeys),[expandedKeys]);
  const rows = useMemo(()=>countRows(filtered.sites,expandedSet),[filtered.sites,expandedSet]);
  const height = Math.min(TREE_HEIGHT,Math.max(rows,3)*ROW_HEIGHT);
  const visibleTokens = useMemo(()=>filteredTokenIds(filtered.sites),[filtered.sites]);
  const rules = rulesOf(selection);
  const ruleCount = (rules.site?.length ?? 0) + (rules.account?.length ?? 0) + (rules.token?.length ?? 0);
  const parentCount = selection.siteIds.length + selection.accountIds.length;
  const setExpanded = (keys:string[]) => setExpandState({scope:scopeKey,keys});
  // 级联勾选会把父级和全部子级一起报上来，折叠回「真正被整块授权的父级」。规则不受影响。
  const onCheck: TreeProps['onCheck'] = keys => onChange({...checkedToSelection(Array.isArray(keys) ? keys : keys.checked,index),rules});
  const selectAllSites = () => onChange({...emptySelection,siteIds:index.sites.map(site=>site.id),rules});
  const clear = () => onChange({...emptySelection,rules:emptyRules});
  const pin = () => onChange(expandSelection(selection,index));
  const selectFiltered = () => onChange(addTokenGrants(selection,visibleTokens,index));
  const titleRender = (node:TreeDataNode) => {
    const info = (node as SourceTreeNode).source;
    if (!info) return null;
    const origin = grantOriginWith(sets,index,info.kind,info.id);
    // 折叠着的父级也直接写出「已选 3 / 12」，不用展开才知道里面挑了几个。
    const grant = info.kind==='token' ? undefined : subtreeGrant(sets,index,info.kind,info.id);
    // Key 行写清它为什么用不了；父级行汇总子树里有多少把 Key 用不了。
    const blocks = info.kind==='token' ? tokenAvailability(index,info.id,rate).blocks : undefined;
    const blocked = info.kind==='token' ? undefined : subtreeBlocks(index,info.kind,info.id,rate);
    return <NodeTitle info={info} origin={origin} readonly={readonly} grant={grant} blocks={blocks} blocked={blocked}/>;
  };
  const modeOptions = readonly
    ? [{value:'all',label:'全部'},{value:'blocked',label:'仅被排除'},{value:'selected',label:'仅已选'}]
    : [{value:'all',label:'全部'},{value:'usable',label:'仅可用'},{value:'blocked',label:'仅被排除'},{value:'selected',label:'仅已选'}];
  // 「全选筛出的 Key」只在真的筛过的时候出现：它把结果钉成显式 Key 清单，
  // 与「全选站点」（跟着站点走，含以后新增）是两种授权，别混用。
  const bulkSelectable = !readonly && (query.trim()!=='' || mode==='usable');
  return <>
    <Flex align="center" gap={8} wrap className="source-picker-toolbar">
      <Input allowClear size="small" placeholder="按站点 / 账号 / Key 名称过滤" value={query} onChange={event=>setQuery(event.target.value)} style={{width:230}}/>
      <Segmented size="small" value={mode} onChange={value=>setMode(value as SourceFilterMode)} options={modeOptions}/>
      <Typography.Text type="secondary" className="source-picker-stat">
        {filtering
          ? `筛出 ${filtered.sites.length} / ${totals.sites} 站点 · ${visibleTokens.length} Key`
          : `共 ${totals.sites} 站点 · ${totals.accounts} 账号 · ${totals.tokens} Key${blockedCount>0 ? `（${blockedCount} 个当前被排除）` : ''}`}
      </Typography.Text>
      <Flex flex={1}/>
      <Space size={6}>
        <Button size="small" onClick={()=>setExpanded(allParentKeys(filtered.sites))}>展开全部</Button>
        <Button size="small" onClick={()=>setExpanded([])}>收起全部</Button>
      </Space>
    </Flex>
    {!readonly && <Flex align="center" gap={6} wrap className="source-picker-actions">
      <Button size="small" onClick={selectAllSites} disabled={disabled}>全选站点</Button>
      {bulkSelectable && <Button size="small" onClick={selectFiltered} disabled={disabled || visibleTokens.length===0} title="把当前筛出的上游 Key 逐个加入勾选（钉成显式清单，之后新增的 Key 不自动包含）">全选筛出的 Key（{visibleTokens.length}）</Button>}
      <Button size="small" onClick={clear} disabled={disabled || (checkedKeys.length===0 && ruleCount===0)}>清空</Button>
      <Button size="small" onClick={pin} disabled={disabled || parentCount===0} title="把选中的站点/账号换成它们此刻的全部上游 Key，之后新增的 Key 不再自动包含">展开为显式列表</Button>
    </Flex>}
    <Card size="small" className="source-picker-tree" styles={{body:{padding:'4px 6px'}}}>
      {filtered.sites.length===0
        ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={mode==='selected' ? '没有来源被授权（未限制来源时这里本来就是空的）' : mode==='blocked' ? '没有来源被排除：当前范围内每个 Key 都可以承载请求' : mode==='usable' ? '当前没有可用的来源：停用、缺密钥或倍率不在窗口内的 Key 都被排除了' : '没有匹配的站点 / 账号 / Key'}/>
        : <Tree
          className="source-tree"
          checkable={!readonly}
          blockNode
          selectable={false}
          showLine={readonly}
          disabled={disabled}
          treeData={treeData}
          checkedKeys={readonly ? undefined : checkedKeys}
          onCheck={readonly ? undefined : onCheck}
          expandedKeys={expandedKeys}
          onExpand={keys=>setExpanded(keys.map(String))}
          height={height}
          itemHeight={ROW_HEIGHT}
          virtual
          titleRender={titleRender}
        />}
    </Card>
  </>;
}

// 授权范围内「现在不会被使用」的来源汇总。行内写原因数量与名字，底部写清倍率窗口来自哪里、
// 改回来之后会立即恢复——避免运营以为勾选已经失效。
function BlockedAlert({rows,rate,unrestricted}:{rows:SourceBlockedRow[];rate?:RateWindow;unrestricted:boolean}){
  if (rows.length===0) return null;
  const summary = summarizeBlocks(rows);
  const names = (values:string[]) => values.length<=3 ? values.join('、') : values.slice(0,3).join('、')+' 等 '+values.length+' 个';
  const title = unrestricted
    ? `全部来源里有 ${rows.length} 个上游 Key 现在不会被使用`
    : `授权范围内有 ${rows.length} 个上游 Key 现在不会被使用`;
  return <Alert
    type="warning"
    showIcon
    className="source-blocked-alert"
    title={title}
    description={<div className="source-blocked-detail">
      {summary.map(item=><div key={item.code}>· {item.text}：{item.count} 个（{names(item.names)}）</div>)}
      {unrestricted && <div className="muted">这个 Key 没有限制来源，所以全部上游 Key 都在范围内；下面这些承载不了请求，请求时会跳过。</div>}
      <div className="muted">这些来源仍保留在授权范围内：站点 / 账号 / Key 重新启用、补上凭证或倍率回到窗口内后立即恢复，只是请求时会被跳过。</div>
      {rateWindowActive(rate) && <div className="muted">倍率窗口来自第 1 节的「实际倍率下限 / 上限」：{rateLimitText(rate?.minRate,rate?.maxRate)}；倍率未确认按超范围处理（未知不等于在范围内）。</div>}
    </div>}/>
}

// 已授权明细：按站点聚合，一行一个站点。来源少时它就是勾选结果的可读版，
// 来源多时它不会像逐项标签那样把抽屉撑爆；只读视图里同一份明细去掉「移除」。
function GrantList({groups,coverage,unrestricted,readonly,onRemove}:{groups:GrantGroup[];coverage:{sites:number;accounts:number;tokens:number;disabled:number};unrestricted:boolean;readonly:boolean;onRemove:(group:GrantGroup)=>void}){
  const [showAll,setShowAll] = useState(false);
  const visible = showAll ? groups : groups.slice(0,GRANT_GROUPS_PREVIEW);
  const hidden = groups.length - visible.length;
  // 一行的 Key 已按 token ID 去重，跨站点行不会重复计数。
  const blocked = groups.reduce((sum,group)=>sum+group.blockedTokens,0);
  const rateBlocked = groups.reduce((sum,group)=>sum+group.rateBlocked,0);
  const summary = unrestricted
    ? '未限制来源：所有启用中的上游 Key 都可以承载这些模型'
    : `覆盖 ${coverage.sites} 站点 · ${coverage.accounts} 账号 · ${coverage.tokens} Key${blocked>0 ? ` · ${blocked} 个当前被排除${rateBlocked>0 ? `（${rateBlocked} 个倍率不符）` : ''}` : ''}`;
  const header = <Flex align="center" gap={8} wrap>
    <Typography.Text strong>{readonly ? '授权明细' : '已授权明细'}</Typography.Text>
    <Typography.Text type="secondary" className="source-grants-summary">{summary}</Typography.Text>
    {groups.length>GRANT_GROUPS_PREVIEW && <Button type="link" size="small" onClick={()=>setShowAll(value=>!value)}>{showAll ? '收起' : '展开全部 '+groups.length+' 个站点'}</Button>}
  </Flex>;
  // 没有任何显式勾选时只留一行说明：antd List 的空态会画一个「暂无数据」，这里没有信息量。
  if (groups.length===0) return <div className="source-grants is-empty">{header}</div>;
  return <List
    size="small"
    className="source-grants"
    header={header}
    dataSource={visible}
    renderItem={group=><GrantRow group={group} readonly={readonly} onRemove={()=>onRemove(group)}/>}
    footer={hidden>0 ? <Button type="link" size="small" onClick={()=>setShowAll(true)}>还有 {hidden} 个站点，展开查看</Button> : undefined}
  />;
}

function GrantRow({group,readonly,onRemove}:{group:GrantGroup;readonly:boolean;onRemove:()=>void}){
  // 一个站点下挂几十个账号 / 上百个 Key 时只先列前几项，其余折成「… 另有 N 个」，
  // 要看全再点开；明细是给人核对的，不该比树还长。
  const [expanded,setExpanded] = useState(false);
  // 整站授权时账号 / Key 级的勾选是冗余的（并集里已经被整站盖住），只写「整站」一行，
  // 免得运营以为它们是另一份独立授权。
  const accountGrants = group.whole ? [] : group.accounts;
  const tokenGrants = group.whole ? [] : group.tokens;
  const accounts = expanded ? accountGrants : accountGrants.slice(0,GRANT_ITEMS_PREVIEW);
  const tokens = expanded ? tokenGrants : tokenGrants.slice(0,GRANT_ITEMS_PREVIEW);
  const restAccounts = accountGrants.length - accounts.length;
  const restTokens = tokenGrants.length - tokens.length;
  const restNames = (values:{name:string}[]) => values.slice(GRANT_ITEMS_PREVIEW,GRANT_ITEMS_PREVIEW+50).map(value=>value.name).join('、');
  return <List.Item
    className={'source-grant-row'+(group.missing?' is-missing':'')}
    actions={readonly ? undefined : [<Button key="remove" type="text" size="small" danger onClick={onRemove}>移除</Button>]}
  >
    <Flex align="center" gap={6} wrap style={{minWidth:0,flex:1}}>
      <Typography.Text strong className="source-grant-site" ellipsis={{tooltip:group.siteName}}>{group.siteName}</Typography.Text>
      {group.missing && <Tag>已不存在</Tag>}
      {!group.missing && group.disabled && <Tag color="default">含停用</Tag>}
      {group.blockedTokens>0 && <Tooltip title="这些 Key 现在承载不了请求，原因见上面「仅被排除」或树上的标记"><Tag color="orange">{group.blockedTokens} 个被排除</Tag></Tooltip>}
      {group.whole && <Tag color="cyan">整站 · {group.accountCount} 账号 / {group.tokenCount} Key</Tag>}
      {accounts.map(account=><Tag key={'account:'+account.id} color={account.disabled?'warning':'purple'}>账号 {account.name} · {account.tokens} Key</Tag>)}
      {tokens.map(token=><Tooltip key={'token:'+token.id} title={grantTokenHint(token)}><Tag color={token.blocks.length>0?'orange':token.disabled?'warning':'blue'}>Key {token.name}{token.blocks.length>0 ? ' · '+token.blocks.map(block=>block.text).join(' / ') : token.accountName && token.accountName!==group.siteName ? ' · '+token.accountName : ''}</Tag></Tooltip>)}
      {restAccounts>0 && <Tooltip title={restNames(accountGrants)}><Button type="link" size="small" onClick={()=>setExpanded(true)}>… 另有 {restAccounts} 个账号</Button></Tooltip>}
      {restTokens>0 && <Tooltip title={restNames(tokenGrants)}><Button type="link" size="small" onClick={()=>setExpanded(true)}>… 另有 {restTokens} 个 Key</Button></Tooltip>}
      {expanded && <Button type="link" size="small" onClick={()=>setExpanded(false)}>收起</Button>}
    </Flex>
  </List.Item>;
}

const grantTokenHint = (token:{detail:string;blocks:SourceBlock[]}):string =>
  token.blocks.length>0 ? token.blocks.map(block=>block.detail).join('；') : token.detail;

// 标题里要同时表达：名字、平台、停用/缺密钥、下游能看到的模型数、是否已被授权，
// 以及它是被规则命中的（规则要改规则，取消勾选没用）。整行定高，名字过长省略。
// blocks 是这把 Key 被排除的原因；blocked 是父级子树里「有几把 Key 被排除」。
function NodeTitle({info,origin,readonly,grant,blocks,blocked}:{info:SourceNodeInfo;origin:GrantOrigin;readonly:boolean;grant?:{granted:number;total:number};blocks?:SourceBlock[];blocked?:{blocked:number;total:number}}){
  const blockedCount = blocks ? blocks.length : 0;
  return <span className={'source-tree-title'+(info.disabledText||blockedCount>0?' is-disabled':'')}>
    <span className="source-tree-name" title={info.name}>{info.name}</span>
    {info.platform && <Tag>{info.platform}</Tag>}
    {info.disabledText && <Tag color="default">{info.disabledText}</Tag>}
    {blocks && blocks.slice(0,NODE_BLOCKS_PREVIEW).map(block=><Tooltip key={block.code} title={block.detail}><Tag color="orange">{block.text}</Tag></Tooltip>)}
    {blockedCount>NODE_BLOCKS_PREVIEW && <Tooltip title={blocks?.slice(NODE_BLOCKS_PREVIEW).map(block=>block.detail).join('；')}><Tag color="orange">+{blockedCount-NODE_BLOCKS_PREVIEW}</Tag></Tooltip>}
    {!blocks && blocked && blocked.blocked>0 && <Tooltip title={'这个节点下面有 '+blocked.blocked+' / '+blocked.total+' 把 Key 现在承载不了请求，展开或切到「仅被排除」看原因'}><span className="source-tree-blocked">{blocked.blocked} 个被排除</span></Tooltip>}
    {info.note && <span className="muted">{info.note}</span>}
    {origin==='rule' && <Tag color="gold">规则</Tag>}
    {readonly && origin!=='none' && <Tag color="green">已授权</Tag>}
    {grant && grant.granted>0 && grant.granted<grant.total && <span className="source-tree-partial">已选 {grant.granted}/{grant.total}</span>}
  </span>;
}

const tokenNote = (token:KeySourceToken) => token.models==null ? '' : token.models+' 模型'+(token.availableModels!=null?' / 可用 '+token.availableModels:'');

// 纯数据节点：不创建任何 React 元素，标题在 titleRender 里按需生成，
// 因此勾选变化不会重建整棵树，虚拟滚动也只渲染可见行。停用原因不在数据里，而是
// 按当前勾选与倍率窗口现算——改一个倍率上下限不该重建整棵树。
function buildTreeData(sites:KeySources['sites']):SourceTreeNode[] {
  return sites.map(site => {
    const accounts = site.accounts ?? [];
    const tokens = accounts.reduce((sum,account)=>sum+(account.tokens?.length ?? 0),0);
    return {
      key: sourceKey('site',site.id),
      title: site.name,
      source: {kind:'site',id:site.id,name:site.name,note:accounts.length+' 账号 · '+tokens+' Key',platform:site.platform,disabledText:site.enabled?'':'停用'},
      children: accounts.map(account => {
        const accountTokens = account.tokens ?? [];
        return {
          key: sourceKey('account',account.id),
          title: account.name,
          source: {kind:'account',id:account.id,name:account.name,note:accountTokens.length+' Key',disabledText:account.enabled?'':'停用'},
          children: accountTokens.map(token => ({
            key: sourceKey('token',token.id),
            isLeaf: true,
            title: token.name,
            source: {kind:'token',id:token.id,name:token.name,note:tokenNote(token)},
          })),
        };
      }),
    };
  });
}

function allParentKeys(sites:KeySources['sites']): string[] {
  const keys:string[] = [];
  for (const site of sites) {
    keys.push(sourceKey('site',site.id));
    for (const account of site.accounts ?? []) keys.push(sourceKey('account',account.id));
  }
  return keys;
}

// 当前展开状态下树里一共有多少行：用来把树框的高度收到刚好够用，
// 小来源不会留一大块空白，大来源封顶后出滚动条。
function countRows(sites:KeySources['sites'],expanded:Set<string>):number {
  let rows = 0;
  for (const site of sites) {
    rows++;
    if (!expanded.has(sourceKey('site',site.id))) continue;
    for (const account of site.accounts ?? []) {
      rows++;
      if (!expanded.has(sourceKey('account',account.id))) continue;
      rows += account.tokens?.length ?? 0;
    }
  }
  return rows;
}
