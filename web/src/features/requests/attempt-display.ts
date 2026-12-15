// FR-PROTO-014, FR-UI-015: pure helpers for attempt conversion and diagnostic presentation.
// Self-contained so web/tests can import this module directly.

export interface AttemptConversionSource {
  clientProtocol?: string | null;
  upstreamProtocol?: string | null;
  converted?: boolean | null;
  diagnosticCode?: string | null;
}

export interface AttemptProtocolInputs {
  client: string;
  upstream: string;
}

function firstNonEmpty(...values: Array<string | null | undefined>): string {
  for (const value of values) {
    const trimmed = (value ?? '').trim();
    if (trimmed !== '') return trimmed;
  }
  return '';
}

// FR-RT-032: attempt rows fall back to the request protocol when no attempt protocol was stored.
export function attemptProtocolInputs(
  data: AttemptConversionSource | null | undefined,
  requestProtocol: string | null | undefined,
): AttemptProtocolInputs | null {
  const client = firstNonEmpty(data?.clientProtocol, requestProtocol);
  const upstream = firstNonEmpty(data?.upstreamProtocol);
  if (client === '' && upstream === '') return null;
  // An upstream protocol alone is shown as a single label, never dropped.
  if (client === '') return { client: upstream, upstream };
  return { client, upstream: upstream || client };
}

// Only an explicit true marks a converted attempt; absent/false stays native.
export function attemptConverted(data: AttemptConversionSource | null | undefined): boolean {
  return data?.converted === true;
}

// FR-PROTO-014: diagnosticCode is a stable gateway-side code separate from the client error code.
// Empty or whitespace-only values are absent and must not be displayed.
export function attemptDiagnosticCode(
  data: AttemptConversionSource | null | undefined,
): string | null {
  const raw = data?.diagnosticCode;
  if (typeof raw !== 'string') return null;
  const code = raw.trim();
  return code === '' ? null : code;
}

// FR-I18N-006: diagnostic codes localize through the errors namespace when a label exists.
export function diagnosticCodeLabelKey(code: string): string {
  return `errors:${code}`;
}
