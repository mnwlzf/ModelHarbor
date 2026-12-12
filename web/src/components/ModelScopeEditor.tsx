import {useMemo,useState} from 'react';
import {Alert,Button,Input,Segmented,Select,Space,Tag,Tooltip,Typography} from 'antd';
import type {KeyPreview,ModelCatalog} from '../api';
import {checkPattern,explainMatch,matchCount,patternKind,patternKindText,regexGlobHint,zeroHitHint,PATTERN_SYNTAX_HINT,type ModelScope} from '../modelmatch';
import {catalogNames,diffPreview,evaluateCatalog,evaluateNames,previewReasonText,type PreviewDiff} from '../model-preview';
import type {SourceSelection} from '../source-tree';

// 模型范围编辑器：mode 二选一 + 允许/排除两行规则 + 本地实时预览。
// 预览用 /model-catalog 的一份快照在浏览器里算，输入过程中不联网；「用服务端校验」
// 才会调一次 preview，并把服务端结果覆盖上来（两边数量不一致时以服务端为准）。
type Props = {
  catalog?: ModelCatalog;
  catalogLoading?: boolean;
  catalogError?: string;
  // 目录接口不可用时的降级名单：已启用路由的名字。
  fallbackNames: string[];
  selection: SourceSelection;
  value?: ModelScope;
  onChange?: (next: ModelScope) => void;
  // 草稿里的实际倍率窗口：服务端 preview 会按它过滤来源，本地预览必须跟着算。
  minRate?: number | null;
  maxRate?: number | null;
  serverPreview?: KeyPreview | null;
  previewLoading?: boolean;
  previewError?: string;
  // 服务端明确拒绝了这份草稿（400）：这不是「校验暂不可用」，本地结果再像也不能当准。
  previewRejected?: boolean;
  onValidate?: () => void;
  disabled?: boolean;
};

const EMPTY_SCOPE: ModelScope = {mode: 'all',allow: [],exclude: []};

export default function ModelScopeEditor({catalog,catalogLoading,catalogError,fallbackNames,selection,value,onChange,minRate,maxRate,serverPreview,previewLoading,previewError,previewRejected,onValidate,disabled}:Props){
  const scope = value ?? EMPTY_SCOPE;
  const [showHidden,setShowHidden] = useState(true);
  // 「这条规则到底认什么」：一个语法说明面板 + 一个试算框，不用拿真 Key 去试。
  const [showSyntax,setShowSyntax] = useState(false);
  const [probe,setProbe] = useState('');
  const names = useMemo(()=>{
    const fromCatalog = catalogNames(catalog);
    return fromCatalog.length>0 ? fromCatalog : fallbackNames;
  }, [catalog,fallbackNames]);
  // 目录可用就按来源 + 静态条件算；目录不可用只能按名字判断授权（degraded）。
  const local = useMemo(()=>catalog ? evaluateCatalog(catalog,selection,scope,{minRate,maxRate}) : evaluateNames(names,scope),[catalog,selection,scope,names,minRate,maxRate]);
  const diff = useMemo(()=>diffPreview(local,serverPreview),[local,serverPreview]);
  const update = (patch: Partial<ModelScope>) => {
    const next: ModelScope = {mode:patch.mode ?? scope.mode,allow:patch.allow ?? scope.allow ?? [],exclude:patch.exclude ?? scope.exclude ?? []};
    onChange?.(next);
  };
  const visibleNames = serverPreview ? serverPreview.visible.map(model=>model.name) : local.visible.map(model=>model.name);
  const hiddenReasons = serverPreview ? serverPreview.hidden.map(model=>({name:model.name,reason:model.reason})) : local.hidden.map(model=>({name:model.name,reason:model.reason}));
  const options = names.map(name=>({value:name,label:name}));
  return <div className="model-scope">
    <div className="model-scope-mode">
      <Segmented disabled={disabled} options={[{value:'all',label:'全部模型'},{value:'allow',label:'仅指定'}]} value={scope.mode} onChange={raw=>update({mode:raw==='allow' ? 'allow' : 'all'})}/>
      <Typography.Text type="secondary">{scope.mode==='allow'
        ? '只有命中「允许」规则的模型才会被授权；排除规则始终优先。'
        : '全部模型，排除规则仍生效（允许规则在「全部模型」下会被忽略）。'}</Typography.Text>
    </div>
    {scope.mode==='allow' && <>
      <label className="model-scope-label">允许（不填 = 一个模型都不授权）</label>
      <Select mode="tags" allowClear disabled={disabled} value={scope.allow ?? []} options={options} onChange={allow=>update({allow})} placeholder="输入模型名或规则，例如 deepseek-*、re:^qwen-\\d+$" tokenSeparators={[',',' ']}/>
      <PatternCounts patterns={scope.allow ?? []} names={names} verb="命中"/>
    </>}
    <label className="model-scope-label">排除（优先于允许）</label>
    <Select mode="tags" allowClear disabled={disabled} value={scope.exclude ?? []} options={options} onChange={exclude=>update({exclude})} placeholder="例如 *-preview、*-vision" tokenSeparators={[',',' ']}/>
    <PatternCounts patterns={scope.exclude ?? []} names={names} verb="排除"/>
    <Typography.Text type="secondary">{PATTERN_SYNTAX_HINT}</Typography.Text>
    <Space size={8} wrap>
      <Button size="small" type="link" style={{padding:0}} onClick={()=>setShowSyntax(v=>!v)}>{showSyntax ? '收起写法说明' : '看看支持哪些写法'}</Button>
      <span className="muted">正则按搜索匹配；`*`、`?` 写在 `re:` 里是量词，不是通配符</span>
    </Space>
    {showSyntax && <SyntaxHelp/>}
    <div className="model-scope-probe">
      <Input size="small" allowClear value={probe} disabled={disabled} onChange={event=>setProbe(event.target.value)} placeholder="试算：输入一个模型名，看它在这份规则下是否可见（例如 gpt-6-astra）"/>
      {probe.trim() ? <ProbeResult scope={scope} name={probe}/> : null}
    </div>
    <div className="model-preview">
      <div className="model-preview-head">
        <Space size={10} wrap>
          <strong>可见 {serverPreview ? serverPreview.visible.length : local.count.visible}</strong>
          <span className="muted">/ 不可见 {serverPreview ? serverPreview.hidden.length : local.count.hidden}（共 {serverPreview ? serverPreview.visible.length + serverPreview.hidden.length : local.count.total} 个模型）</span>
          <Tag color={serverPreview ? 'green' : 'default'}>{serverPreview ? '服务端结果 v'+serverPreview.version : '本地实时预览'}</Tag>
        </Space>
        <Space size={8} wrap>
          <Button size="small" type={showHidden ? 'primary' : 'default'} onClick={()=>setShowHidden(v=>!v)}>{showHidden ? '收起原因' : '展开原因'}</Button>
          {onValidate && <Button size="small" loading={previewLoading} disabled={disabled} onClick={onValidate}>用服务端校验</Button>}
        </Space>
      </div>
      <div className="model-preview-list">
        {visibleNames.length===0 ? <span className="muted">按当前规则和来源，这个 Key 看不到任何模型</span> : visibleNames.map(name=><Tag color="geekblue" key={name}>{name}</Tag>)}
      </div>
      {showHidden && hiddenReasons.length>0 && <div className="model-preview-list">
        {hiddenReasons.map(model=><Tag key={model.name}>{model.name}<span className="muted"> {previewReasonText(model.reason)}</span></Tag>)}
      </div>}
      {!serverPreview && !catalog && !catalogLoading && <Alert style={{marginTop:10}} type="info" showIcon title="模型目录接口不可用，这里只按模型规则判断" description={catalogError?'模型目录加载失败（'+catalogError+'），来源可用性与计费状态未参与计算。':'来源可用性与计费状态未参与计算，名单以「已启用路由」为上限。'}/>}
      {catalogLoading && <Typography.Text type="secondary">正在读取模型目录…</Typography.Text>}
      {diff?.countMismatch && <Alert style={{marginTop:10}} type="warning" showIcon title={'本地预览（'+diff.localVisible+'）与服务端校验（'+diff.serverVisible+'）数量不一致，以服务端为准'} description={<DiffDetail diff={diff}/>}/>}
      {diff?.totalMismatch && <Alert style={{marginTop:10}} type="warning" showIcon title="模型目录快照与服务端不一致" description={'本地快照共 '+diff.localTotal+' 个模型，服务端 '+diff.serverTotal+' 个；目录刚刷新过或本地快照过期。目录版本变化时会自动重新拉取，保存前建议再校验一次。'}/>}
      {serverPreview?.warnings?.length ? <Alert style={{marginTop:10}} type="warning" showIcon title="规则提醒" description={serverPreview.warnings.join('；')}/> : null}
      {previewError && (previewRejected
        ? <Alert style={{marginTop:10}} type="error" showIcon title="服务端拒绝了这份规则，上面的结果只是本地估算" description={previewError}/>
        : <Alert style={{marginTop:10}} type="warning" showIcon title="服务端校验暂不可用，上面的结果是本地估算" description={previewError}/>)}
    </div>
  </div>;
}

// 差异明细：每个只有一边认为可见的模型都带上另一边的原因，运营不用再去「展开原因」
// 里翻。另一边目录里根本没有这个模型时直说，那通常意味着本地快照过期。
function DiffDetail({diff}:{diff:PreviewDiff}){
  const side = (items:{name:string;reason?:string}[],who:string,missing:string) =>
    items.map(item => item.name+'（'+(item.reason ? who+'：'+previewReasonText(item.reason) : missing)+'）').join('、');
  return <div>
    {diff.onlyLocalReasons.length>0 && <div>只有本地认为可见：{side(diff.onlyLocalReasons,'服务端','服务端目录里没有这个模型')}</div>}
    {diff.onlyServerReasons.length>0 && <div>只有服务端认为可见：{side(diff.onlyServerReasons,'本地','本地目录里没有这个模型')}</div>}
    {diff.reasonChanges.map(change=><div key={change.name}>{change.name}：本地「{previewReasonText(change.local)}」→ 服务端「{previewReasonText(change.server)}」</div>)}
  </div>;
}

// 每条规则后面跟「命中 N 个」：运营能立刻看出规则是不是写空了。写空了不再只是
// 标红——直接说这条规则现在认什么、该改成什么。
function PatternCounts({patterns,names,verb}:{patterns:string[];names:string[];verb:string}){
  if(patterns.length===0)return null;
  const rows = patterns.map(pattern=>{
    const problem = checkPattern(pattern);
    // 单条规则的命中数直接复用它自己的判定，避免「计数」和「授权」两套实现。
    const matched = problem ? 0 : matchCount({mode:'allow',allow:[pattern]},names);
    return {pattern,problem,matched};
  });
  return <div className="model-scope-patterns">
    {rows.map(({pattern,problem,matched})=>{
      const kind = patternKind(pattern);
      return <Tooltip key={pattern} title={problem || (patternKindText[kind]+' · 匹配 '+matched+' 个模型名称')}>
        <Tag color={problem || matched===0 ? 'red' : 'default'}>{pattern}<span className="muted"> {problem ? '语法错误' : verb+' '+matched+' 个'}</span></Tag>
      </Tooltip>;
    })}
    {rows.filter(row=>!row.problem).flatMap(row=>{
      // 写法本身可疑（`re:` 里拿 `*` 当通配）就一直提示；只是恰巧没命中的才提一次。
      const globHint = regexGlobHint(row.pattern);
      const text = globHint ?? (row.matched===0 ? zeroHitHint(row.pattern) ?? '这条规则没有命中任何模型：精确名和通配都要整串相等，想匹配一组请用 `*`' : undefined);
      return text ? [<div className="model-scope-pattern-hint" key={'hint:'+row.pattern}>{text}</div>] : [];
    })}
  </div>;
}

// 写法说明：把「能识别什么」写在控件旁边，而不是等运营去读文档。
function SyntaxHelp(){
  const rows:[string,string,string][] = [
    ['精确名','deepseek-v4-pro','整串相等，大小写不敏感'],
    ['通配','deepseek-* / gpt-?','整串匹配；`*` 任意长度、`?` 正好一个字符'],
    ['正则','re:^qwen-(max|plus)$','Go RE2，按搜索匹配；要整串请自己写 `^…$`'],
    ['正则（字面量）','re:/^gpt-\\d+$/i','外层的 /…/ 只是外壳，flags 只保留 i、m、s'],
    ['排除','*-preview','排除优先于允许，两种模式下都生效'],
  ];
  return <div className="model-scope-syntax">
    <table>
      <thead><tr><th>写法</th><th>例子</th><th>怎么匹配</th></tr></thead>
      <tbody>{rows.map(([name,example,rule])=><tr key={name}>
        <td>{name}</td><td><code>{example}</code></td><td>{rule}</td>
      </tr>)}</tbody>
    </table>
    <Typography.Text type="secondary">{'RE2 的常用写法都能用：`\\d`、`\\w`、`\\s`、`[abc]`、`{2,3}`、`(?:…)`、`a|b`、`(?i)`、`^…$`。注意 `*`、`+`、`?` 是量词：`re:gpt-*` 只匹配 gp / gpt / gptt…，想通配请写 `gpt-*`（不带 `re:`）或 `re:gpt-.*`。不支持 `(?!`、`(?<=`、`\\1` 这类写法（RE2 没有先行/后行断言和反向引用）；要「排除一类」请用排除规则。'}</Typography.Text>
  </div>;
}

// 试算：这个名字到底被哪条规则放行或被哪条规则挡下。命中数、预览、网关三处判定
// 共用 explainMatch，不会出现「试算说可以、真请求说不行」。只回答规则这一层，
// 来源是否可用要看下面的预览。
function ProbeResult({scope,name}:{scope:ModelScope;name:string}){
  const match = explainMatch(scope,name);
  const clean = name.trim();
  return <div className={'model-scope-probe-result '+(match.allowed ? 'ok' : 'deny')}>
    <Tag color={match.allowed ? 'green' : 'red'}>{match.allowed ? '规则放行' : '规则拒绝'}</Tag>
    <span className="muted">
      {scope.mode==='all' ? '全部模型模式：除排除规则外都放行' : '仅指定模式：必须命中允许规则'}
      {scope.mode==='allow' && (match.allowHits.length>0 ? '；允许命中：'+match.allowHits.join('、') : '；没有允许规则命中')}
      {match.excludeHits.length>0 ? '；排除命中：'+match.excludeHits.join('、') : ''}
      {'（只看规则；来源是否可用见下面的预览）'}
    </span>
    {!match.allowed && scope.mode==='allow' && match.excludeHits.length===0 && <span className="model-scope-probe-tip">要不要写成 `{clean}*` 或 `re:{clean}`？</span>}
  </div>;
}

