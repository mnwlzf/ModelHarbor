// FR-RT-011/014, FR-UX-022: smoothed success rate and sample display for planner candidates.
// The planner emits successRate / samples as optional (omitempty) fields: an absent rate is
// unknown and must never be shown as 0, while a real 0 is preserved. Self-contained so
// web/tests can import this module directly.

export interface CandidateRateSource {
  successRate?: number | null;
  samples?: number | null;
}

export interface CandidateRateView {
  successRate: number;
  samples: number | null;
}

export function candidateRate(
  candidate: CandidateRateSource | null | undefined,
): CandidateRateView | null {
  const rate = candidate?.successRate;
  if (typeof rate !== 'number' || !Number.isFinite(rate)) return null;
  const samples = candidate?.samples;
  return {
    successRate: rate,
    samples: typeof samples === 'number' && Number.isFinite(samples) ? samples : null,
  };
}
