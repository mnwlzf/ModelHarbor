// Pure cache-composition helpers (FR-BILL-029/030/031/032). No UI or framework imports,
// so web/tests can import this module directly.

export interface CacheCompositionInput {
  input?: number | bigint | null;
  cacheRead?: number | bigint | null;
  cacheCreation?: number | bigint | null;
  prompt?: number | bigint | null;
}

export interface CacheComposition {
  /** Prompt-side total as reported by the backend. */
  prompt: bigint;
  miss: bigint;
  read: bigint;
  write: bigint;
  /** Truncated 0..100 for bar geometry; null when the denominator is unknown. */
  missPercent: number | null;
  readPercent: number | null;
  writePercent: number | null;
  hasPrompt: boolean;
}

function toBig(value: number | bigint | null | undefined): bigint {
  if (typeof value === 'bigint') return value;
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) return BigInt(Math.trunc(value));
  return 0n;
}

function barPercent(part: bigint, total: bigint): number | null {
  if (total <= 0n || part < 0n) return null;
  const pct = (part * 100n) / total;
  return pct >= 100n ? 100 : Number(pct);
}

// FR-BILL-029: the prompt side is input + cacheRead + cacheCreation (output never enters the
// hit-rate denominator). A zero prompt total is unknown, never 0%, and bars truncate down.
export function cacheComposition(input: CacheCompositionInput): CacheComposition {
  const miss = toBig(input.input);
  const read = toBig(input.cacheRead);
  const write = toBig(input.cacheCreation);
  const prompt = input.prompt === null || input.prompt === undefined ? miss + read + write : toBig(input.prompt);
  return {
    prompt,
    miss,
    read,
    write,
    missPercent: barPercent(miss, prompt),
    readPercent: barPercent(read, prompt),
    writePercent: barPercent(write, prompt),
    hasPrompt: prompt > 0n,
  };
}

export interface CacheSavingsInput {
  matched?: number | null;
  unpriced?: number | null;
  savingsRows?: number | null;
}

export interface CacheSavingsParts {
  /** Settled rows (with an amount or without) that could contribute tokens. */
  settled: number;
  /** Rows that took part in the per-row net-savings calculation. */
  savingsRows: number;
  /** Settled rows excluded from net savings because a required field was missing. */
  unincluded: number;
}

// FR-BILL-031: only rows with input tokens and all five cost/token fields take part; the
// card names both the participating and the excluded rows instead of implying a full sum.
export function cacheSavingsParts(input: CacheSavingsInput): CacheSavingsParts {
  const count = (value: number | null | undefined): number =>
    typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.trunc(value) : 0;
  const settled = count(input.matched) + count(input.unpriced);
  const savingsRows = Math.min(count(input.savingsRows), settled);
  return { settled, savingsRows, unincluded: Math.max(0, settled - savingsRows) };
}

export interface CacheTrendInput {
  matched?: number | null;
  unpriced?: number | null;
  prompt?: number | bigint | null;
  cacheRead?: number | bigint | null;
}

// FR-BILL-030: a day with no settled rows or no reported prompt-side tokens is unknown;
// the trend must not draw a zero-height bar for it.
export function hasCacheTrendData(day: CacheTrendInput): boolean {
  const settled =
    (typeof day.matched === 'number' && day.matched > 0 ? day.matched : 0) +
    (typeof day.unpriced === 'number' && day.unpriced > 0 ? day.unpriced : 0);
  return settled > 0 && toBig(day.prompt) > 0n;
}

// FR-BILL-032: a partial bucket can still contribute known positive tokens.
// The aggregate does not say which prompt segment was missing, so a zero
// in any prompt segment is only conclusive when all settled rows reported it.
export function reportedPromptValue(
  stats: { matched: number; unpriced: number; unreported: number },
  value: number,
): number | null {
  return stats.matched + stats.unpriced > 0 && (value > 0 || stats.unreported === 0) ? value : null;
}

export function cacheGroupRef(group: { kind: string; id: number; name: string }): string {
  return `${group.kind}:${group.kind === 'model' ? group.name : group.id}`;
}

export function matchesCacheGroup(group: { name: string; detail: string }, search: string): boolean {
  const term = search.trim().toLowerCase();
  return !term || [group.name, group.detail].some((value) => value.toLowerCase().includes(term));
}
