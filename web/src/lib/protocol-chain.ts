// FR-PROTO-013, FR-RT-013: a converted candidate carries both the client protocol and the
// upstream protocol it is converted to. Pure and self-contained so web/tests can import it.

export interface ProtocolChain {
  client: string;
  upstream: string;
  converted: boolean;
}

// Returns null when no client protocol is known (nothing truthful to chain).
// A missing upstream protocol means the request stays native on the client protocol.
export function protocolChain(
  clientProtocol: string | null | undefined,
  upstreamProtocol: string | null | undefined,
): ProtocolChain | null {
  const client = (clientProtocol ?? '').trim();
  if (client === '') return null;
  const upstreamRaw = (upstreamProtocol ?? '').trim();
  const upstream = upstreamRaw === '' ? client : upstreamRaw;
  return { client, upstream, converted: upstream !== client };
}
