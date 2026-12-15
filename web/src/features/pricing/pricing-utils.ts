// Pure price-audit helpers (FR-BILL-024/025/026). The "only show ..." controls are a
// presentation filter: they never change the backend's totals or the report window.
// No UI or framework imports, so web/tests can import this module directly.

export type PriceFlag = 'raised' | 'lowered' | 'multi_level' | 'above_peers' | 'above_configured';

export const PRICE_FLAGS: readonly PriceFlag[] = [
  'raised',
  'lowered',
  'multi_level',
  'above_peers',
  'above_configured',
];

export function isPriceFlag(value: string | null | undefined): value is PriceFlag {
  return value !== null && value !== undefined && (PRICE_FLAGS as readonly string[]).includes(value);
}

export function normalizePriceFlag(value: string | null | undefined): PriceFlag | '' {
  return isPriceFlag(value) ? value : '';
}

export interface FlagLike {
  flags?: string[] | null;
}

export interface UpstreamIdentity extends FlagLike {
  model: string;
  siteId: number;
  accountId: number;
  tokenId: number;
}

export interface ChangeLike {
  model: string;
  siteId: number;
  accountId: number;
  tokenId: number;
  direction: string;
  ratio: string | null;
}

export function upstreamIdentity(upstream: Pick<UpstreamIdentity, 'model' | 'siteId' | 'accountId' | 'tokenId'>): string {
  return `${upstream.model}|${upstream.siteId}|${upstream.accountId}|${upstream.tokenId}`;
}

export function matchesPriceFlag(upstream: FlagLike, flag: PriceFlag | '' | undefined): boolean {
  if (!flag) return true;
  const flags = upstream.flags ?? [];
  switch (flag) {
    case 'raised':
      return flags.includes('raised');
    case 'lowered':
      return flags.includes('lowered');
    case 'multi_level':
      return flags.includes('tiered') || flags.includes('mixed');
    case 'above_peers':
      return flags.includes('above_peers');
    case 'above_configured':
      return flags.includes('above_configured');
    default:
      return true;
  }
}

export function filterPriceUpstreams<T extends FlagLike>(upstreams: T[], flag: PriceFlag | '' | undefined): T[] {
  if (!flag) return upstreams;
  return upstreams.filter((upstream) => matchesPriceFlag(upstream, flag));
}

// Exact decimal comparison so price ratios never go through a float. Unknown values sort last.
export function compareDecimalStrings(a: string | null | undefined, b: string | null | undefined): number {
  const left = parseDecimal(a);
  const right = parseDecimal(b);
  if (left === null && right === null) return 0;
  if (left === null) return 1;
  if (right === null) return -1;
  if (left.negative !== right.negative) return left.negative ? -1 : 1;
  const sign = left.negative ? -1 : 1;
  const integerCompare = compareDigits(left.integer, right.integer);
  if (integerCompare !== 0) return sign * integerCompare;
  // Fractional digits compare place by place: 0.05 < 0.5 even though "05" and "5" look alike
  // after stripping leading zeros.
  const fractionLength = Math.max(left.fraction.length, right.fraction.length);
  const leftFraction = left.fraction.padEnd(fractionLength, '0');
  const rightFraction = right.fraction.padEnd(fractionLength, '0');
  if (leftFraction === rightFraction) return 0;
  return sign * (leftFraction < rightFraction ? -1 : 1);
}

interface DecimalParts {
  negative: boolean;
  integer: string;
  fraction: string;
}

function parseDecimal(raw: string | null | undefined): DecimalParts | null {
  if (raw === null || raw === undefined) return null;
  const value = raw.trim();
  if (!/^-?\d+(?:\.\d+)?$/.test(value)) return null;
  const negative = value.startsWith('-');
  const unsigned = negative ? value.slice(1) : value;
  const [integerRaw, fractionRaw = ''] = unsigned.split('.');
  return {
    negative,
    integer: integerRaw.replace(/^0+(?=\d)/, '') || '0',
    fraction: fractionRaw.replace(/0+$/, ''),
  };
}

function compareDigits(a: string, b: string): number {
  const left = a.replace(/^0+/, '');
  const right = b.replace(/^0+/, '');
  if (left.length !== right.length) return left.length < right.length ? -1 : 1;
  if (left === right) return 0;
  return left < right ? -1 : 1;
}

// FR-BILL-024: raises first, then by ratio descending (exact decimal order). Unknown ratios last.
export function sortPriceChanges<T extends ChangeLike>(changes: T[]): T[] {
  return [...changes].sort((left, right) => {
    const leftUp = left.direction === 'up' ? 0 : 1;
    const rightUp = right.direction === 'up' ? 0 : 1;
    if (leftUp !== rightUp) return leftUp - rightUp;
    const ratioCompare = compareDecimalStrings(right.ratio, left.ratio);
    if (ratioCompare !== 0) return ratioCompare;
    const ratioSign = right.direction === 'up' ? 1 : -1;
    if (left.direction !== right.direction) return ratioSign;
    return (
      left.model.localeCompare(right.model) ||
      left.siteId - right.siteId ||
      left.accountId - right.accountId ||
      left.tokenId - right.tokenId
    );
  });
}

export function filterPriceChanges<T extends ChangeLike>(
  changes: T[],
  upstreams: UpstreamIdentity[],
  flag: PriceFlag | '' | undefined,
): T[] {
  if (!flag) return changes;
  if (flag === 'raised') return changes.filter((change) => change.direction === 'up');
  if (flag === 'lowered') return changes.filter((change) => change.direction === 'down');
  const allowed = new Set(filterPriceUpstreams(upstreams, flag).map((upstream) => upstreamIdentity(upstream)));
  return changes.filter((change) => allowed.has(upstreamIdentity(change)));
}
