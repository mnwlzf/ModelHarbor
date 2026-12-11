import { useMemo, useState } from 'react';
import { Button, Segmented, Space, Table, Tooltip, type TableColumnsType } from 'antd';
import { ApartmentOutlined, InfoCircleOutlined, RightOutlined, TableOutlined } from '@ant-design/icons';
import { Link } from 'react-router-dom';
import { type PoolModelSummary, type PoolSourceSummary } from '../../api';
import { poolModelState } from '../../pool-status';
import { probeFlowLink } from '../../probeFlowText';
import { KEY_COLUMN_LIMIT, keyCell, keyTitle, keyUsable, matrixTones, modelReach, siteKeyGroups, siteReach, siteReachText, unreachableReasons, type MatrixTone } from '../../pool-matrix';
import ModelPoolDetail from './ModelPoolDetail';

const toneOf = (tone: MatrixTone) => `pool-chip tone-${tone}`;
const TONES = Object.keys(matrixTones) as MatrixTone[];

/**
 * The model × key matrix: one row per model, one column per upstream key.
 *
 * The page used to show one card per model and hide every key behind a modal,
 * so answering "which of my twelve keys can serve this model?" meant opening
 * cards one by one. Here the answer is a single row, and the protocol-level
 * evidence expands inline instead of in a dialog.
 *
 * With dozens of keys one column per key stops being an overview, so above
 * KEY_COLUMN_LIMIT every site starts as one summary cell (how many of its keys
 * are 可用 / 未验证 / 受阻 / 不含) and opens into its key columns on click.
 */
export default function ModelPoolMatrix({ models, sources, siteId, loading, showReasons, onSchedule }: {
  models: PoolModelSummary[];
  sources: PoolSourceSummary[];
  siteId?: number;
  loading?: boolean;
  /** The unreachable tab explains itself in the row instead of the first click. */
  showReasons: boolean;
  onSchedule: (model: PoolModelSummary) => void;
}) {
  const [expanded, setExpanded] = useState<string[]>([]);
  // 'auto' opens every key column while the key count stays readable; the two
  // explicit modes and the per-site overrides are the operator's own choice.
  const [mode, setMode] = useState<'auto' | 'keys' | 'sites'>('auto');
  const [overrides, setOverrides] = useState<Record<number, boolean>>({});
  const byToken = useMemo(() => new Map(sources.map(s => [s.tokenId, s])), [sources]);
  const groups = useMemo(() => siteKeyGroups(sources).filter(g => siteId === undefined || g.siteId === siteId), [sources, siteId]);
  const rows = useMemo(() => siteId === undefined ? models : models.filter(m => m.sources.some(s => byToken.get(s.tokenId)?.siteId === siteId)), [models, siteId, byToken]);
  const toggle = (name: string) => setExpanded(old => old.includes(name) ? old.filter(v => v !== name) : [...old, name]);
  const defaultOpen = sources.length <= KEY_COLUMN_LIMIT;
  const siteOpen = (siteId: number) => overrides[siteId] ?? (mode === 'keys' ? true : mode === 'sites' ? false : defaultOpen);
  const toggleSite = (siteId: number) => setOverrides(old => ({ ...old, [siteId]: !siteOpen(siteId) }));
  const allOpen = groups.every(group => siteOpen(group.siteId));

  const columns: TableColumnsType<PoolModelSummary> = [
    {
      title: '模型', key: 'model', fixed: 'left', width: 280,
      render: (_, model) => {
        const state = poolModelState(model.state);
        const open = expanded.includes(model.name);
        const reasons = showReasons ? unreachableReasons(model, byToken) : [];
        return <div className="pool-model">
          <button type="button" className="pool-model-toggle" aria-expanded={open} onClick={() => toggle(model.name)}>
            <RightOutlined className="pool-model-caret" rotate={open ? 90 : 0}/>
            <span className="pool-model-name">{model.name}</span>
          </button>
          <div className="pool-model-meta">
            <Tooltip title={state.hint}><span className={toneOf(state.tone)}>{state.toneLabel}</span></Tooltip>
            <span>{model.routeId ? `入口 #${model.routeId} · v${model.routeVersion}` : '通过探测后自动生成入口'}</span>
          </div>
          {reasons.length > 0 && <div className="pool-model-reasons">{reasons.slice(0, 3).map(reason =>
            <span key={reason.code} className={`pool-reason tone-${reason.tone}`}>{reason.count > 1 ? `${reason.count} 把 Key ` : ''}{reason.label}</span>)}</div>}
        </div>;
      },
    },
    {
      title: '可用 Key', key: 'reach', width: 120,
      render: (_, model) => {
        const reach = modelReach(model);
        // "N / M Key 可用" only makes sense when M counts the keys that actually
        // carry this model; keys that never listed it stay in the detail.
        if (!reach.holders) return <span className="pool-reach-none">无候选 Key</span>;
        return <div className="pool-reach">
          <div className="pool-reach-num"><strong>{reach.ready}</strong><em>/ {reach.holders}</em><span>可用</span></div>
          <div className="pool-meter"><i style={{ width: reach.percent + '%' }}/></div>
        </div>;
      },
    },
    ...groups.map(group => {
      if (!siteOpen(group.siteId)) {
        return {
          title: <button type="button" className="pool-site-head" onClick={() => toggleSite(group.siteId)} title="展开这个站点的 Key">
            <strong>{group.siteName}</strong>
            <span>{group.keys.length} 把 Key <RightOutlined/></span>
          </button>,
          key: 'site-' + group.siteId,
          width: 80,
          render: (_: unknown, model: PoolModelSummary) => {
            const reach = siteReach(model, group.keys);
            return <Tooltip title={siteReachText(group.siteName, reach) + '（点击展开 Key）'}>
              <button type="button" className="pool-site-cell" onClick={() => toggleSite(group.siteId)} aria-label={`${group.siteName}：${reach.ready} 把 Key 可用，点击展开`}>
                {reach.holders === 0
                  ? <span className="muted">不含</span>
                  : <>
                    <span className="pool-site-num"><strong>{reach.ready}</strong><em>/ {reach.total}</em></span>
                    {/* 分母只数提供该模型的 Key，所以堆叠条也只画这三类，不含「不含」 */}
                    <span className="pool-site-bar">{TONES.map(tone => tone !== 'absent' && reach[tone] ? <i key={tone} className={`tone-${tone}`} style={{ flex: reach[tone] }}/> : null)}</span>
                  </>}
              </button>
            </Tooltip>;
          },
        };
      }
      return {
        title: <button type="button" className="pool-site-head is-open" onClick={() => toggleSite(group.siteId)} title="收起为站点汇总">
          <strong>{group.siteName}</strong>
          <span>{group.keys.length} 把 Key · 收起</span>
        </button>,
        children: group.keys.map(key => ({
          title: <Tooltip title={keyTooltip(key)}><div className={'pool-key-head' + (keyUsable(key) ? '' : ' is-off')}>
            <strong>{keyTitle(key)}</strong>
            <span>{key.accountName || '—'}</span>
          </div></Tooltip>,
          key: 'key-' + key.tokenId,
          width: 112,
          render: (_: unknown, model: PoolModelSummary) => {
            const cell = keyCell(model.sources.find(s => s.tokenId === key.tokenId), key);
            return <Tooltip title={cell.detail}><span className={toneOf(cell.tone)}>{cell.label}</span></Tooltip>;
          },
        })),
      };
    }),
    {
      title: '操作', key: 'actions', fixed: 'right', width: 124,
      render: (_, model) => {
        const holder = model.sources.find(s => s.holds)?.tokenId;
        return <Space size={4}>
          <Button size="small" type="link" disabled={!model.routeId} onClick={() => onSchedule(model)}>调度</Button>
          <Link to={probeFlowLink({ tab: 'timeline', tokenId: holder, model: model.name })}>探测记录</Link>
        </Space>;
      },
    },
  ];

  return <>
    {groups.length > 0 && <div className="pool-matrix-bar">
      <span className="pool-matrix-count">共 <strong>{groups.reduce((n, group) => n + group.keys.length, 0)}</strong> 把 Key<i/><strong>{groups.length}</strong> 个站点</span>
      <span className="pool-matrix-label">Key 列</span>
      <Segmented className="pool-mode" size="small" value={allOpen ? 'keys' : 'sites'} options={[
        { value: 'sites', label: <span className="pool-mode-option"><ApartmentOutlined/>按站点汇总</span> },
        { value: 'keys', label: <span className="pool-mode-option"><TableOutlined/>每把 Key 一列</span> },
      ]} onChange={value => { setOverrides({}); setMode(value === 'keys' ? 'keys' : 'sites'); }}/>
      <span className="pool-matrix-hint"><InfoCircleOutlined/>{allOpen ? '点站点名可收起为汇总' : '点站点名或单元格可展开它的 Key'}</span>
    </div>}
    <Table<PoolModelSummary> className="pool-matrix" rowKey="name" size="small" columns={columns} dataSource={rows} pagination={false} loading={loading}
      scroll={{ x: 'max-content' }} rowClassName={model => 'pool-row' + (expanded.includes(model.name) ? ' is-open' : '')}
      expandable={{ expandedRowKeys: expanded, onExpandedRowsChange: keys => setExpanded(keys as string[]), showExpandColumn: false, expandedRowRender: model => <ModelPoolDetail model={model} sources={byToken}/> }}/>
  </>;
}

const keyTooltip = (key: PoolSourceSummary) => {
  const lines = [`${key.siteName || '站点'} / ${key.accountName || '账号'} / ${keyTitle(key)}`];
  if (!key.active) lines.push('站点、账号或 Key 已停用');
  if (!key.hasKey) lines.push('没有可用凭证');
  if (key.active && key.hasKey && !key.enabled) lines.push('自动维护已关闭');
  if (key.active && key.hasKey && key.enabled && !key.autoProbe) lines.push('真实探测未开启');
  lines.push(`目录 ${key.modelCount} 个模型`);
  return <div>{lines.map(line => <div key={line}>{line}</div>)}</div>;
};

export const matrixLegend = TONES.map(tone => ({ tone, ...matrixTones[tone] }));
