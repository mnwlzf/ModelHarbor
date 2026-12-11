import type {ReactNode} from 'react';
import {Card,Tooltip} from 'antd';

// 一屏上的「几个数」都走这一个组件：卡片外观、悬浮说明与可点交互只在这里定义，
// 页面只负责给标签、数值和一句话注解，不各自拼 div 与样式类。
export type StatItem = {
  key: string;
  label: ReactNode;
  // 标签右侧的小徽标（例如「上游实报」「去重」）。
  badge?: ReactNode;
  value: ReactNode;
  // 数值下方的一句话；有 hint 时整句可悬浮查看更完整的口径说明。
  note?: ReactNode;
  hint?: ReactNode;
  loading?: boolean;
  // 传了 onClick 就渲染成可点卡片：概览条用它把「结论」点成「筛选条件」。
  onClick?: () => void;
  active?: boolean;
};

export default function StatGrid({items}:{items:StatItem[]}){
  return <div className="stats stat-grid">
    {items.map(item=>{
      const card=<Card key={item.key} className={`stat-card${item.onClick?' is-clickable':''}${item.active?' is-active':''}`} loading={item.loading} onClick={item.onClick} hoverable={!!item.onClick}>
        <div className="stat-label">{item.label}{item.badge&&<span>{item.badge}</span>}</div>
        <div className="stat-value">{item.value}</div>
        <div className="stat-note">{item.hint?<Tooltip title={item.hint}><span>{item.note}</span></Tooltip>:item.note}</div>
      </Card>;
      return card;
    })}
  </div>;
}
