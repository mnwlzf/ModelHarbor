// FR-UI-013, FR-RT-003/004/006, FR-POOL-035: shared routing helpers and query keys.
import i18n from '@/i18n';
import { DASH } from '@/lib/format';
import type { BusinessState } from '@/lib/status';

export const PROTOCOLS = ['chat', 'messages', 'responses', 'gemini'] as const;
export const PROBE_STATUSES = ['pending', 'passed', 'failed', 'retry'] as const;
export const CHANNEL_STATES = ['ready', 'cooling', 'disabled'] as const;
export const STRATEGIES = ['priority', 'round_robin', 'fair_share', 'cost_first', 'stable_first', 'balanced'] as const;
export const LIMITED_STRATEGIES: ReadonlySet<string> = new Set(['fair_share', 'cost_first', 'stable_first', 'balanced']);
export const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;
export const MAX_PAGE_SIZE = 50;

export const routingKeys = {
  all: ['routing'] as const,
  pools: (params: { page: number; pageSize: number; search: string; reach: string; siteId: number | undefined }) =>
    ['routing', 'pools', params] as const,
  routes: () => ['routing', 'routes'] as const,
  sites: () => ['routing', 'sites'] as const,
  keys: () => ['routing', 'keys'] as const,
  gateway: (routeId: number) => ['routing', 'route', routeId, 'gateway'] as const,
  preview: (routeId: number) => ['routing', 'route', routeId, 'preview'] as const,
  health: (routeId: number) => ['routing', 'route', routeId, 'health'] as const,
};

export function limitedStrategy(strategy: string | null | undefined): boolean {
  return !!strategy && LIMITED_STRATEGIES.has(strategy);
}

export function businessStateOf(state: string): BusinessState | null {
  switch (state) {
    case 'available':
    case 'pending':
    case 'blocked':
    case 'disabled':
      return state;
    default:
      return null;
  }
}

export function errorCodeLabel(code: string | null | undefined): string {
  if (!code) return DASH;
  const key = `errors:${code}`;
  return i18n.exists(key) ? i18n.t(key) : `${code}?`;
}

export function formatLocale(language: string | null | undefined): string {
  if (!language || language === 'pseudo') return 'zh-CN';
  return language;
}

export function nameOrId(name: string | null | undefined, id: number | null | undefined): string {
  if (name && name.trim() !== '') return name;
  if (id !== null && id !== undefined) return `#${id}`;
  return DASH;
}

export function parseMicroInput(value: string | null | undefined): number | null {
  if (value === null || value === undefined) return null;
  const trimmed = value.trim();
  if (trimmed === '') return null;
  if (!/^\d+$/.test(trimmed)) return null;
  const parsed = Number(trimmed);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

export function microInputValue(micro: number | null | undefined): string {
  if (micro === null || micro === undefined) return '';
  return String(micro);
}

export function countDistinct<T>(items: readonly T[], pick: (item: T) => string | number): number {
  return new Set(items.map(pick)).size;
}

export function compareByOrder(order: readonly string[], a: string, b: string): number {
  const indexA = order.indexOf(a);
  const indexB = order.indexOf(b);
  const left = indexA === -1 ? order.length : indexA;
  const right = indexB === -1 ? order.length : indexB;
  return left - right;
}

export function sortProtocols(protocols: readonly string[]): string[] {
  return [...protocols].sort((a, b) => compareByOrder(PROTOCOLS, a, b));
}

export function positiveIntParam(value: string | null | undefined): number | undefined {
  if (!value) return undefined;
  const parsed = Number(value);
  if (!Number.isSafeInteger(parsed) || parsed < 1) return undefined;
  return parsed;
}

export function pageSizeParam(value: string | null | undefined, fallback = 20): number {
  const parsed = Number(value);
  if (!Number.isSafeInteger(parsed) || parsed < 1 || parsed > MAX_PAGE_SIZE) return fallback;
  return parsed;
}
