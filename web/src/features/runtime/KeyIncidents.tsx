// 单 Key 诊断的事故卡片：把一段时间讲成几件事，每件事固定四栏 —— 发生了什么 / 影响 /
// 证据 / 建议。证据是可核对的（事件号、请求号、时间段）；推断出来的结论写在「发生了什么」里。
import {Skeleton} from 'antd';
import {formatClock} from '../../time';
import type {Incident} from '../../runtime-incidents';

export default function KeyIncidents({incidents, pending}: {incidents: Incident[]; pending?: boolean}) {
  // 事件还在路上时不能先说「这段时间一切正常」——那会把「还没查到」说成「没事」。
  if (pending) return <section className="rt-inc"><h3>这段时间发生了什么</h3><Skeleton active title={false} paragraph={{rows: 4}}/></section>;
  if (!incidents.length) return null;
  return <section className="rt-inc">
    <h3>这段时间发生了什么（{incidents.length} 件事）</h3>
    <div className="rt-inc-list">
      {incidents.map(incident => <article key={incident.key} className={`rt-inc-card is-${incident.tone}`}>
        <header>
          <span className={`rt-badge is-${incident.tone}`}>{incident.tone === 'act' ? '要处理' : '注意'}</span>
          <strong>{incident.title}</strong>
          <time>{incident.from && incident.to ? `${formatClock(incident.from)}–${formatClock(incident.to)}` : formatClock(incident.at)}</time>
        </header>
        <dl>
          <div><dt>发生了什么</dt><dd>{incident.what}</dd></div>
          <div><dt>影响</dt><dd>{incident.impact}</dd></div>
          <div><dt>证据</dt><dd><ul>{incident.evidence.map(line => <li key={line}>{line}</li>)}</ul></dd></div>
          <div><dt>建议</dt><dd>{incident.advice}</dd></div>
        </dl>
      </article>)}
    </div>
  </section>;
}
