import { useId, useState } from 'react';
import { Flex, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { ConsumptionDay } from '@/api/types';
import { formatNumber } from '@/lib/format';
import { tokenVolume } from './report-data';

export function DailyUsageChart({ days, metric, locale }: { days: ConsumptionDay[]; metric: 'tokens' | 'requests'; locale: string }) {
  const { t } = useTranslation('reports');
  const gradient = useId();
  const [activeDay, setActiveDay] = useState<string>();
  const values = days.map((day) => metric === 'tokens' ? tokenVolume(day) : day.requests);
  const maximum = Math.max(0, ...values);
  const magnitude = 10 ** Math.floor(Math.log10(Math.max(1, maximum) / 4));
  const step = Math.max(1, Math.ceil(maximum / (4 * magnitude)) * magnitude);
  const width = 720;
  const left = 56;
  const right = 704;
  const top = 18;
  const bottom = 205;
  const x = (index: number) => days.length > 1 ? left + index * (right - left) / (days.length - 1) : (left + right) / 2;
  const y = (value: number) => bottom - value / (4 * step) * (bottom - top);
  const points = values.map((value, index) => `${x(index)},${y(value)}`).join(' ');
  const selected = days.findIndex((day) => day.day === activeDay);
  const compact = new Intl.NumberFormat(locale, { notation: 'compact', maximumFractionDigits: 1 });
  const main = metric === 'tokens' ? t('tokens') : t('requests');
  const describe = (day: ConsumptionDay, index: number) => t('chartPoint', {
    day: day.day, metric: main, value: formatNumber(values[index] ?? 0, locale),
  });

  return <Flex vertical gap="small">
    <Flex wrap gap="middle"><Typography.Text type="secondary">{main}</Typography.Text>{metric === 'tokens' && <Typography.Text type="secondary">{t('chartCacheLegend')}</Typography.Text>}</Flex>
    <svg viewBox={`0 0 ${width} 242`} width="100%" role="group" aria-label={t('activity')}>
      <defs><linearGradient id={gradient} x2="0%" y2="100%"><stop stopColor="var(--mh-chart-1)" stopOpacity={0.24} /><stop offset="100%" stopColor="var(--mh-chart-1)" stopOpacity={0.02} /></linearGradient></defs>
      {[0, 1, 2, 3, 4].map((tick) => <g key={tick}>
        <line x1={left} x2={right} y1={y(tick * step)} y2={y(tick * step)} stroke="var(--mh-text-secondary)" strokeOpacity={0.25} strokeDasharray="4 5" />
        <text x={left - 8} y={y(tick * step) + 4} textAnchor="end" fill="var(--mh-text-secondary)" fontSize={12}>{compact.format(tick * step)}</text>
      </g>)}
      {days.length > 1 && <polygon points={`${x(0)},${bottom} ${points} ${x(days.length - 1)},${bottom}`} fill={`url(#${gradient})`} />}
      {metric === 'tokens' && <polyline points={days.map((day, index) => `${x(index)},${y(day.cacheRead)}`).join(' ')} fill="none" stroke="var(--mh-chart-2)" strokeWidth={2} strokeDasharray="5 4" />}
      <polyline points={points} fill="none" stroke="var(--mh-chart-1)" strokeWidth={3} strokeLinejoin="round" />
      {days.map((day, index) => <g key={day.day}>
        {(index === 0 || index === days.length - 1 || index % Math.ceil(days.length / 6) === 0) && <text x={x(index)} y={228} textAnchor="middle" fill="var(--mh-text-secondary)" fontSize={12}>{day.day.slice(5)}</text>}
        <circle cx={x(index)} cy={y(values[index] ?? 0)} r={selected === index ? 6 : 3} fill="var(--mh-chart-1)" />
        <circle cx={x(index)} cy={y(values[index] ?? 0)} r={10} fill="transparent" tabIndex={0} role="img" aria-label={describe(day, index)} onFocus={() => setActiveDay(day.day)} onBlur={() => setActiveDay(undefined)} onMouseEnter={() => setActiveDay(day.day)} onMouseLeave={() => setActiveDay(undefined)} />
      </g>)}
    </svg>
    <Typography.Text type="secondary">{selected >= 0 && days[selected] ? describe(days[selected], selected) : t('chartHint')}</Typography.Text>
  </Flex>;
}
