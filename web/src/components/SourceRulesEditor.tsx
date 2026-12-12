import {useState,type ReactNode} from 'react';
import {Badge,Button,Card,Flex,Input,List,Space,Tag,Tooltip,Typography} from 'antd';
import {CloseOutlined,GlobalOutlined,KeyOutlined,UserOutlined} from '@ant-design/icons';
import type {SourceRules} from '../api';
import {SOURCE_RULES_MAX_PER_LEVEL,addSourceRules,ruleSyntax,type RuleHit,type SourceKind} from '../source-tree';

// 名字规则编辑器：站点名 / 账号名 / Key 名三层各一张 antd Card。
// 规则是「写一次，以后同名的新对象自动进来」的授权方式，所以每条规则旁边必须
// 一直显示它现在命中了谁：写空了、对象还没出现、改名了都能当场看出来。
type Level = {kind:SourceKind;label:string;hint:string;placeholder:string;icon:ReactNode};

const LEVELS:Level[] = [
  {kind:'site',label:'站点名',hint:'命中站点 = 该站点下所有账号（含以后新增）',placeholder:'例如 sub-*、re:^备用',icon:<GlobalOutlined/>},
  {kind:'account',label:'账号名',hint:'命中账号 = 该账号下所有上游 Key',placeholder:'例如 *-prod、re:^team-\\d+$',icon:<UserOutlined/>},
  {kind:'token',label:'Key 名',hint:'命中单个上游 Key',placeholder:'例如 ds-*、re:^sk-',icon:<KeyOutlined/>},
];

const SYNTAX_LABEL = {exact:'精确',glob:'通配',regex:'正则'} as const;

type Props = {
  rules:SourceRules;
  hits:RuleHit[];
  disabled?:boolean;
  onChange:(next:SourceRules)=>void;
};

export default function SourceRulesEditor({rules,hits,disabled,onChange}:Props){
  return <Flex vertical gap={10} className="source-rules">
    <Flex align="baseline" gap={8} wrap>
      <Typography.Text strong>名字规则</Typography.Text>
      <Typography.Text type="secondary" className="source-rules-intro">命中即授权，与上面的勾选取并集；以后新建的站点 / 账号 / Key 只要名字命中就自动进来，不用再来勾一次。语法与模型规则一致：`*`、`?` 通配按整串匹配，`re:` 正则按搜索匹配（要整串请写 `^…$`）。</Typography.Text>
    </Flex>
    {LEVELS.map(level=><RuleLevelCard
      key={level.kind}
      level={level}
      rules={rules[level.kind] ?? []}
      hits={hits.filter(hit=>hit.kind===level.kind)}
      disabled={disabled}
      onChange={patterns=>onChange({...rules,[level.kind]:patterns})}
    />)}
    <Typography.Text type="secondary" className="source-rules-syntax">
      语法与模型规则相同：精确名、<code>*</code> 任意长度 / <code>?</code> 单字符通配、<code>re:</code> 开头按 RE2 正则（不支持 <code>(?!</code> 这类断言和反向引用）。精确名和通配整串匹配，正则按搜索匹配（要整串请写 <code>^…$</code>）；大小写不敏感。每层最多 {SOURCE_RULES_MAX_PER_LEVEL} 条，逗号或回车分隔多条。
    </Typography.Text>
  </Flex>;
}

function RuleLevelCard({level,rules,hits,disabled,onChange}:{level:Level;rules:string[];hits:RuleHit[];disabled?:boolean;onChange:(next:string[])=>void}){
  const [draft,setDraft] = useState('');
  const [error,setError] = useState('');
  const hitCount = new Set(hits.flatMap(hit=>hit.ids)).size;
  const commit = () => {
    if (!draft.trim()) return;
    const result = addSourceRules(rules,draft);
    if (result.added.length>0) onChange(result.patterns);
    // 有被拒绝的规则就把输入框留着，方便就地改；全部加进去了才清空。
    setError(result.error ?? '');
    if (!result.error) setDraft('');
  };
  const remove = (pattern:string) => onChange(rules.filter(value=>value!==pattern));
  return <Card
    size="small"
    className="source-rule-card"
    title={<Flex align="center" gap={8}><span className="source-rule-icon">{level.icon}</span><span>{level.label}规则</span></Flex>}
    extra={<Space size={4}>
      <Tag color={rules.length?'gold':'default'}>{rules.length} 条</Tag>
      {rules.length>0 && <Tag color={hitCount?'green':'default'}>命中 {hitCount}</Tag>}
    </Space>}
  >
    <Typography.Text type="secondary" className="source-rule-hint">{level.hint}</Typography.Text>
    {rules.length>0 && <List
      size="small"
      split={false}
      dataSource={rules}
      renderItem={pattern=>{
        const hit = hits.find(item=>item.rule===pattern);
        const names = hit?.names ?? [];
        const problem = hit?.problem;
        return <List.Item
          key={pattern}
          className={'source-rule-item'+(problem?' is-invalid':names.length===0?' is-empty':'')}
          actions={[<Tooltip key="remove" title="删除这条规则"><Button type="text" size="small" danger icon={<CloseOutlined/>} aria-label={'删除规则 '+pattern} disabled={disabled} onClick={()=>remove(pattern)}/></Tooltip>]}
        >
          <Flex align="center" gap={8} style={{minWidth:0,flex:1}}>
            <Typography.Text code ellipsis={{tooltip:pattern}} className="source-rule-pattern">{pattern}</Typography.Text>
            <Tag className="source-rule-syntax">{SYNTAX_LABEL[ruleSyntax(pattern)]}</Tag>
            {problem
              ? <Tooltip title={problem}><span><Badge status="error" text="语法错误"/></span></Tooltip>
              : names.length===0
                ? <Tooltip title="现在没有对象命中它；以后出现同名对象会自动生效"><span><Badge status="default" text="暂无命中"/></span></Tooltip>
                : <Tooltip title={names.slice(0,50).join('、')+(names.length>50?' 等 '+names.length+' 个':'')}>
                  <span><Badge status="success" text={<span>命中 {names.length}<span className="muted">：{names.slice(0,3).join('、')}{names.length>3?'…':''}</span></span>}/></span>
                </Tooltip>}
          </Flex>
        </List.Item>;
      }}
    />}
    <Input.Search
      size="small"
      allowClear
      disabled={disabled}
      value={draft}
      placeholder={level.placeholder}
      enterButton="添加"
      onChange={event=>{setDraft(event.target.value);if(error)setError('');}}
      onSearch={commit}
    />
    {error && <Typography.Text type="danger" className="source-rule-error">{error}</Typography.Text>}
  </Card>;
}
