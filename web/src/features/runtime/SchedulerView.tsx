// 调度与额度：探测在做什么、钱花在哪、为什么被拦。
//
// 探测事件与调度决策来自 /probe-flow/timeline（按 6 小时切块取全），今日额度来自
// /observability/budget。两者口径不同：前者是所选时间范围，后者是「今天」。
import {useMemo, useState} from 'react';
import {Alert, Empty, Select, Skeleton, Table, Tag} from 'antd';
import {reasonText} from '../../api';
import {logRangeText, type LogRange} from '../../probeFlowText';
import {probeErrorLabel, probeTierLabel} from '../../probeFlowText';
import {pauseStates, probeBursts, probePace, queueSummary, skipReasons, tierLanes, wasteRanking} from '../../runtime-schedule';
import {keyLabels} from '../../runtime-board';
import {formatClock} from '../../time';
import type {RuntimeData} from './useRuntimeData';

export default function SchedulerView({data, range, onOpenKey}: {data: RuntimeData; range: LogRange; onOpenKey: (tokenId: number) => void}) {
  const lanes = useMemo(() => tierLanes(data.probeItems), [data.probeItems]);
  const reasons = useMemo(() => skipReasons(data.probeItems), [data.probeItems]);
  const ranking = useMemo(() => wasteRanking(data.probeItems, data.budget.data?.items || []), [data.probeItems, data.budget.data]);
  const pauses = useMemo(() => pauseStates(data.budgetEvents, data.probeItems), [data.budgetEvents, data.probeItems]);
  const labels = useMemo(() => keyLabels(data.keys), [data.keys]);
  const queue = useMemo(() => queueSummary(data.keys), [data.keys]);
  const pace = useMemo(() => probePace(data.probeItems, data.toMs), [data.probeItems, data.toMs]);
  const [focus, setFocus] = useState<number>();
  const focusId = focus ?? ranking[0]?.tokenId;
  const focusProbes = useMemo(() => data.probeItems.filter(item => item.kind === 'event' && item.tokenId === focusId).sort((a, b) => Date.parse(b.at) - Date.parse(a.at)), [data.probeItems, focusId]);
  const bursts = useMemo(() => (focusId ? probeBursts(data.probeItems, focusId) : []), [data.probeItems, focusId]);

  if (data.loading) return <div className="rt-log is-loading">{Array.from({length: 4}, (_, index) => <Skeleton key={index} active title={false} paragraph={{rows: 3}}/>)}</div>;
  const probesPending = data.pending.probes;
  const budgetItems = data.budget.data?.items || [];
  const used = budgetItems.reduce((sum, item) => sum + item.used, 0);
  const tokens = budgetItems.reduce((sum, item) => sum + item.tokens, 0);
  const rejected = budgetItems.reduce((sum, item) => sum + item.rejected, 0);
  const events = data.probeItems.filter(item => item.kind === 'event');
  const costed = events.filter(item => item.costSource === 'actual' && item.costUsd).length;
  const stale = pauses.filter(state => state.probesAfterPause > 0);
  const name = (tokenId: number) => labels.get(tokenId) || `Key #${tokenId}`;

  return <>
    {data.probesTruncated && <Alert type="warning" showIcon title="探测与调度记录太多，统计不完整" description={range === '7d'
      ? '7 天范围内每 6 小时的记录都超过单次上限，这里只统计了每段最近的一部分。把时间范围调到 24 小时以内即可看到完整结果。'
      : '这段时间里有的时段探测与调度记录加起来超过 1000 条，那一段只统计了最近的一部分。下面的探测次数、跳过原因与排行都会偏少，结论以「是否 403」「是否连探」为准。'}/>}
    <section className="rt-bd-kpis">
      <div className="rt-bd-kpi"><span className="rt-bd-kpi-label">今日探测（额度口径）</span><strong>{used.toLocaleString('zh-CN')}</strong><span className="rt-bd-kpi-sub">{logRangeText[range]}内探测事件 {events.length.toLocaleString('zh-CN')} 次</span></div>
      <div className="rt-bd-kpi"><span className="rt-bd-kpi-label">今日探测 token</span><strong>{tokens.toLocaleString('zh-CN')}</strong><span className="rt-bd-kpi-sub">来自 /observability/budget</span></div>
      <div className="rt-bd-kpi is-wait"><span className="rt-bd-kpi-label">金额已对账</span><strong>{costed} / {events.length}</strong><span className="rt-bd-kpi-sub">其余只有 token，金额待上游账本</span></div>
      <div className="rt-bd-kpi is-wait"><span className="rt-bd-kpi-label">今日被额度拦下</span><strong>{rejected.toLocaleString('zh-CN')}</strong><span className="rt-bd-kpi-sub">只拦自动探测，不影响转发</span></div>
      <div className={`rt-bd-kpi ${stale.length ? 'is-wait' : ''}`}><span className="rt-bd-kpi-label">标记暂停但仍在探测</span><strong>{stale.length}</strong><span className="rt-bd-kpi-sub">暂停标记与实际状态不一致</span></div>
      <div className={`rt-bd-kpi ${pace.ratio >= 2 ? 'is-wait' : ''}`}><span className="rt-bd-kpi-label">最近 {pace.recentHours} 小时探测</span><strong>{pace.recent}</strong><span className="rt-bd-kpi-sub">此前 {pace.previousHours} 小时 {pace.previous} 次{pace.ratio ? ` · 折算同长度 ${pace.ratio.toFixed(1)} 倍` : ''}</span></div>
    </section>

    <section className="rt-bd-panel">
      <header><h3>优先级车道</h3><span className="muted">P0 最高；每一轮从最高优先级开始，高优先级为空才轮到下一档。探测与调度决策分开计数</span></header>
      <Table size="small" pagination={false} rowKey="tier" loading={probesPending} dataSource={lanes} columns={[
        {title: '档位', render: (_, row) => <span><Tag>{row.priority}</Tag>{row.label}</span>},
        {title: '探测', dataIndex: 'probes', align: 'right'},
        {title: '通过', dataIndex: 'passed', align: 'right'},
        {title: '失败', dataIndex: 'failed', align: 'right', render: value => (value ? <span className="rt-num-act">{value}</span> : value)},
        {title: '待重试', dataIndex: 'retry', align: 'right'},
        {title: '安排', dataIndex: 'reserved', align: 'right'},
        {title: '跳过', dataIndex: 'skipped', align: 'right'},
      ]}/>
    </section>

    <div className="rt-bd-cols">
      <section className="rt-bd-panel">
        <header><h3>为什么这一轮没安排探测</h3><span className="muted">调度决策里「跳过」的原因</span></header>
        {probesPending ? <Skeleton active title={false} paragraph={{rows: 4}}/> : reasons.length === 0 ? <Empty description="这段时间没有跳过"/> : <ul className="rt-sc-bars">
          {reasons.map(reason => {
            const peak = reasons[0].count;
            return <li key={reason.reason}><span className="rt-sc-bar-label">{reason.label}</span><i style={{width: `${Math.max(2, reason.count / peak * 100)}%`}}/><b>{reason.count}</b></li>;
          })}
        </ul>}
      </section>
      <section className="rt-bd-panel">
        <header><h3>排队情况（现在）</h3><span className="muted">逾期不是故障，是被闸门压住</span></header>
        <p className="rt-sc-line">排队 <strong>{queue.queue}</strong> 个模型，其中 <strong>{queue.overdue}</strong> 个已过计划时间，分布在 {queue.keysWithOverdue} 把 Key 上。</p>
        <p className="muted">接口给出的阻塞原因：{queue.blocked.map(item => `${item.count} 把「${item.label}」`).join('、')}</p>
        {queue.keysWithOverdue > 0 && !queue.blocked.some(item => /额度|速率|上限/.test(item.label)) && <Alert type="info" showIcon title="逾期项和阻塞原因对不上" description="有 Key 存在逾期模型，但没有任何一把的阻塞原因是额度或速率。这个口径需要后端确认。"/>}
      </section>
    </div>

    <section className="rt-bd-panel">
      <header><h3>无效探测排行</h3><span className="muted">按探测次数排；403 是上游拒绝这把 Key 的凭证；今日被拦次数来自额度接口</span></header>
      <Table size="small" rowKey="tokenId" pagination={{pageSize: 10, hideOnSinglePage: true}} loading={probesPending} dataSource={ranking} columns={[
        {title: 'Key', render: (_, row) => <button type="button" className="rt-link" onClick={() => onOpenKey(row.tokenId)}>{labels.get(row.tokenId) || row.tokenName}</button>},
        {title: '探测', dataIndex: 'probes', align: 'right'},
        {title: '失败', dataIndex: 'failed', align: 'right'},
        {title: '通过', dataIndex: 'passed', align: 'right'},
        {title: '403', dataIndex: 'authRejected', align: 'right', render: value => (value ? <span className="rt-num-act">{value}</span> : value)},
        {title: 'token', dataIndex: 'tokens', align: 'right', render: value => value.toLocaleString('zh-CN')},
        {title: '今日被拦', dataIndex: 'rejectedToday', align: 'right', render: value => (value == null ? '—' : value.toLocaleString('zh-CN'))},
        {title: '建议', dataIndex: 'advice', render: value => <Tag color={value === '正常' ? 'green' : 'orange'}>{value}</Tag>},
      ]}/>
    </section>

    <section className="rt-bd-panel">
      <header><h3>暂停标记是否属实</h3><span className="muted">最近一次「额度耗尽暂停」之后还在探测，就是标记没清</span></header>
      {probesPending ? <Skeleton active title={false} paragraph={{rows: 4}}/> : pauses.length === 0 ? <Empty description="这段时间没有暂停"/> : <Table size="small" pagination={false} rowKey="tokenId" loading={probesPending} dataSource={pauses} columns={[
        {title: 'Key', render: (_, row) => <button type="button" className="rt-link" onClick={() => onOpenKey(row.tokenId)}>{name(row.tokenId)}</button>},
        {title: '暂停于', dataIndex: 'pausedAt', render: value => formatClock(value)},
        {title: '之后有恢复事件', render: (_, row) => (row.resumedAt && Date.parse(row.resumedAt) > Date.parse(row.pausedAt) ? '有' : '没有')},
        {title: '暂停后探测次数', dataIndex: 'probesAfterPause', align: 'right', render: value => (value ? <span className="rt-num-act">{value}</span> : value)},
      ]}/>}
    </section>

    <section className="rt-bd-panel">
      <header>
        <h3>单 Key 探测时间线</h3>
        <Select size="small" style={{width: 260}} value={focusId} onChange={setFocus} options={ranking.slice(0, 30).map(row => ({value: row.tokenId, label: `${labels.get(row.tokenId) || row.tokenName}（${row.probes} 次）`}))} placeholder="选一把 Key"/>
      </header>
      {probesPending ? <Skeleton active title={false} paragraph={{rows: 5}}/> : !focusId ? <Empty description="这段时间没有探测"/> : <>
        {bursts.length > 0
          ? <div className="rt-sc-bursts">{bursts.map(burst => <div key={burst.from} className="rt-sc-burst">
            <strong>{formatClock(burst.from)}–{formatClock(burst.to)}</strong>
            <span>连探 {burst.count} 次 · {burst.models} 个不同模型{burst.authRejected ? ` · 403 × ${burst.authRejected}` : ''}</span>
          </div>)}</div>
          : <p className="muted">这把 Key 没有连探（两分钟内连续 5 次以上）。</p>}
        {bursts.length > 0 && <p className="muted">连探不是同一个模型的重试：一次连探扫的是多条线路，调度器在逐条确认一个不会恢复的故障。</p>}
        <Table size="small" rowKey="id" pagination={{pageSize: 10, hideOnSinglePage: true}} dataSource={focusProbes.slice(0, 60)} columns={[
          {title: '时间', dataIndex: 'at', width: 96, render: value => formatClock(value)},
          {title: '模型', dataIndex: 'model'},
          {title: '档位', dataIndex: 'tier', width: 110, render: value => probeTierLabel(value)},
          {title: '结果', dataIndex: 'status', width: 90, render: value => <Tag color={value === 'passed' ? 'green' : value === 'failed' ? 'red' : 'orange'}>{value === 'passed' ? '通过' : value === 'failed' ? '失败' : value === 'retry' ? '待重试' : value}</Tag>},
          {title: '原因', render: (_, row) => probeErrorLabel(row.errorCode, reasonText) + (row.httpStatus ? `（HTTP ${row.httpStatus}）` : '')},
          {title: 'token', align: 'right', render: (_, row) => (row.inputTokens + row.outputTokens).toLocaleString('zh-CN')},
          {title: '金额', render: (_, row) => (row.costSource === 'actual' && row.costUsd ? `$${row.costUsd}` : '待对账')},
        ]}/>
      </>}
    </section>
  </>;
}
