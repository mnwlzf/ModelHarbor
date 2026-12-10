import { Fragment, useMemo, useState } from 'react';
import { Empty, Input, Tooltip } from 'antd';
import { RightOutlined } from '@ant-design/icons';
import { Link } from 'react-router-dom';
import { num, reasonText, type ModelPoolProbe, type PoolModelSummary, type PoolSourceModel, type PoolSourceSummary } from '../../api';
import ProtocolCapabilities from '../../components/ProtocolCapabilities';
import { poolState } from '../../pool-status';
import { firstBlockedProbe, probeFlowLink } from '../../probeFlowText';
import { formatTime } from '../../time';
import { keyCell, keyTitle, matrixTones, protocolName, type KeyCell, type MatrixTone } from '../../pool-matrix';

const probeResult = (status: string) => status === 'passed' ? '通过' : status === 'failed' ? '失败' : status === 'retry' ? '暂时失败' : status === 'unsupported' ? '上游未提供' : '待探测';
const latest = (probes: ModelPoolProbe[], field: 'testedAt' | 'trafficAt') => probes.map(p => p[field]).filter(Boolean).sort().at(-1);
const probeSummary = (probes: ModelPoolProbe[]) => {
  const count = (status: string) => probes.filter(p => p.status === status).length;
  const parts = [['passed', '通过'], ['failed', '失败'], ['retry', '暂时失败'], ['unsupported', '上游未提供']].map(([status, label]) => [count(status), label] as const).filter(([n]) => n > 0).map(([n, label]) => `${n} ${label}`);
  return parts.length ? parts.join(' · ') : '尚未探测';
};

type Row = { source: PoolSourceModel; info?: PoolSourceSummary; cell: KeyCell; siteId: number; siteName: string };

/**
 * Every key of one model, one row per key, grouped by site.
 *
 * The old card hid this behind a modal that stacked one card per key, so three
 * sites with four keys each already meant scrolling past a dozen cards to
 * compare them. A model with fifty keys must not become a fifty-row wall
 * either: the four verdicts are filter chips with their counts, so "which keys
 * are blocked?" is one click, and the per-protocol evidence stays one more
 * click away on the key itself.
 */
export default function ModelPoolDetail({ model, sources }: { model: PoolModelSummary; sources: Map<number, PoolSourceSummary> }) {
  const [tone, setTone] = useState<'all' | MatrixTone>('all');
  const [keyword, setKeyword] = useState('');
  const [open, setOpen] = useState<number[]>([]);
  const holders = model.sources.filter(s => s.holds);
  const others = model.sources.filter(s => !s.holds);
  // 「为什么不可用」跟着真正受阻的来源与协议走：多 Key 时不能选中一把完全正常
  // 的 Key，而计费/冷却类阻塞没有 model 维度的 failed 事件，带 model 会落空。
  const blocked = firstBlockedProbe(holders);
  const blockedLink = blocked && probeFlowLink({ tab: 'timeline', tokenId: blocked.tokenId, model: blocked.status === 'failed' ? model.name : undefined, status: blocked.status });
  const rows = useMemo(() => {
    const order = new Map([...sources.keys()].map((id, index) => [id, index]));
    return model.sources.map(source => {
      const info = sources.get(source.tokenId);
      return { source, info, cell: keyCell(source, info), siteId: info?.siteId ?? -source.tokenId, siteName: info?.siteName || '来源已删除', order: order.get(source.tokenId) ?? Number.MAX_SAFE_INTEGER };
    }).sort((a, b) => a.order - b.order);
  }, [model, sources]);
  const counts = useMemo(() => {
    const out: Record<'all' | MatrixTone, number> = { all: rows.length, ready: 0, unverified: 0, blocked: 0, absent: 0 };
    for (const row of rows) out[row.cell.tone]++;
    return out;
  }, [rows]);
  const filter = keyword.trim().toLowerCase();
  const visible = rows.filter(row => (tone === 'all' || row.cell.tone === tone)
    && (!filter || `${row.siteName} ${row.info?.accountName ?? ''} ${keyTitle(row.info ?? { tokenId: row.source.tokenId })}`.toLowerCase().includes(filter)));
  const sites: { siteId: number; siteName: string; rows: Row[] }[] = [];
  for (const row of visible) {
    const last = sites[sites.length - 1];
    if (last && last.siteId === row.siteId) last.rows.push(row);
    else sites.push({ siteId: row.siteId, siteName: row.siteName, rows: [row] });
  }
  const toggle = (tokenId: number) => setOpen(old => old.includes(tokenId) ? old.filter(v => v !== tokenId) : [...old, tokenId]);
  const filters: { key: 'all' | MatrixTone; label: string }[] = [{ key: 'all', label: '全部' }, ...(Object.keys(matrixTones) as MatrixTone[]).map(key => ({ key, label: matrixTones[key].label }))];
  return <section className="pool-detail">
    <header className="pool-detail-head">
      <div>
        <strong>来源与协议详情</strong>
        <span>{model.holderSources} 把 Key 含此模型{others.length ? ` · 另有 ${others.length} 把不含，不计入可用统计` : ''}</span>
      </div>
      {blockedLink && <Link to={blockedLink} className="pool-detail-why">为什么不可用 <RightOutlined/></Link>}
    </header>
    {rows.length > 0 && <div className="pool-detail-filters">
      {filters.map(item => <button key={item.key} type="button" className={`pool-filter${tone === item.key ? ' is-active' : ''}`} aria-pressed={tone === item.key} onClick={() => setTone(item.key)}>
        {item.key === 'all' ? <span className="pool-filter-label">全部</span> : <span className={`pool-chip tone-${item.key}`}>{item.label}</span>}
        <strong>{counts[item.key]}</strong>
      </button>)}
      <Input.Search className="pool-detail-search" placeholder="搜索 Key / 账号 / 站点" value={keyword} onChange={e => setKeyword(e.target.value)} allowClear size="small"/>
    </div>}
    {visible.length ? <div className="pool-detail-scroll"><table className="pool-detail-table">
      <thead><tr><th>来源 Key</th><th>状态</th><th>协议</th><th>最近探测</th><th>最近流量</th><th>操作</th></tr></thead>
      <tbody>{sites.map(site => <Fragment key={site.siteId}>
        <tr className="pool-detail-group"><td colSpan={6}>{site.siteName}<span>{site.rows.length} 把 Key</span></td></tr>
        {site.rows.map(({ source, info, cell }) => {
          const isOpen = open.includes(source.tokenId);
          const tested = latest(source.protocols, 'testedAt');
          const traffic = source.protocols.filter(p => p.trafficAt).sort((a, b) => (a.trafficAt < b.trafficAt ? 1 : -1))[0];
          const url = info ? `/upstream?siteId=${info.siteId}&segment=keys&modelKey=${info.tokenId}&keyTab=pool` : '/upstream';
          const name = keyTitle(info ?? { tokenId: source.tokenId });
          return <Fragment key={source.tokenId}>
            <tr className={'pool-detail-key' + (source.holds ? '' : ' is-excluded') + (isOpen ? ' is-open' : '')}>
              <td>{source.holds
                ? <button type="button" className="pool-key-toggle" aria-expanded={isOpen} onClick={() => toggle(source.tokenId)}><RightOutlined className="pool-model-caret" rotate={isOpen ? 90 : 0}/><span><strong>{name}</strong><em>{info?.accountName || '—'}</em></span></button>
                : <div className="pool-key-static"><strong>{name}</strong><em>{info?.accountName || '—'}</em></div>}</td>
              <td><Tooltip title={cell.detail}><span className={`pool-chip tone-${cell.tone}`}>{cell.label}</span></Tooltip></td>
              <td className="pool-detail-protos">{source.holds
                ? source.protocols.map(probe => { const state = poolState(probe.routeState); return <Tooltip key={probe.protocol} title={`${protocolName(probe.protocol)}：${state.detail}`}><span className={`pool-proto tone-${state.tone}`}>{protocolName(probe.protocol)} · {state.detail}</span></Tooltip>; })
                : <span className="pool-detail-excluded">{cell.detail}</span>}</td>
              <td>{source.holds ? probeSummary(source.protocols) : '—'}<div className="pool-muted">{source.holds ? formatTime(tested) : '不参与探测'}</div></td>
              <td>{traffic ? `${traffic.trafficHttpStatus || '—'} / ${traffic.trafficDurationMs} ms` : '暂无流量'}<div className="pool-muted">{traffic ? formatTime(traffic.trafficAt) : '—'}</div>{traffic?.trafficErrorCode && <div className="pool-detail-error">{reasonText(traffic.trafficErrorCode)}</div>}</td>
              <td className="pool-detail-links"><Link to={probeFlowLink({ tab: 'timeline', tokenId: source.tokenId, model: model.name })}>探测记录</Link><Link to={url}>管理此 Key</Link></td>
            </tr>
            {isOpen && source.holds && <tr className="pool-detail-proto"><td colSpan={6}>
              <table className="pool-proto-table">
                <thead><tr><th>协议</th><th>通道状态</th><th>能力证据</th><th>最近探测</th><th>探测 HTTP / 用时</th><th>最近流量</th><th>有效至</th></tr></thead>
                <tbody>{source.protocols.map(probe => {
                  const state = poolState(probe.routeState);
                  return <tr key={probe.protocol}>
                    <td><span className="pool-detail-protocol">{protocolName(probe.protocol)}</span></td>
                    <td><Tooltip title={state.hint}><span className={`pool-chip tone-${state.tone}`}>{state.label}</span></Tooltip></td>
                    <td className="pool-detail-caps"><ProtocolCapabilities probe={probe} compact/></td>
                    <td>{probeResult(probe.status)}<div className="pool-muted">{formatTime(probe.testedAt)}</div></td>
                    <td>{probe.testedAt ? `${probe.httpStatus || '—'} / ${probe.durationMs} ms` : '—'}<div className="pool-muted">输入 {num(probe.input)} / 输出 {num(probe.output)}</div></td>
                    {/* 探测证据只说明探针看到了什么；这一格是真实请求最近一次的状态码，
                        两者可能不一致（探针通过但真实请求 429），必须分开显示。 */}
                    <td>{probe.trafficAt ? `${probe.trafficHttpStatus || '—'} / ${probe.trafficDurationMs} ms` : '暂无流量'}<div className="pool-muted">{probe.trafficAt ? formatTime(probe.trafficAt) : '—'}</div>{probe.trafficErrorCode && <div className="pool-muted">{reasonText(probe.trafficErrorCode)}</div>}</td>
                    <td>{probe.supportStatus === 'supported' ? '永久（失败即切换）' : formatTime(probe.validUntil)}{probe.errorCode && <div className="pool-detail-error">{reasonText(probe.errorCode)}</div>}</td>
                  </tr>;
                })}</tbody>
              </table>
            </td></tr>}
          </Fragment>;
        })}
      </Fragment>)}</tbody>
    </table></div> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={rows.length ? '没有符合筛选的 Key' : '当前没有 Key 来源，等待上游重新发现并探测'}/>}
  </section>;
}
