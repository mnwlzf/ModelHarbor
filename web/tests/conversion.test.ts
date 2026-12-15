import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { candidateRate } from '../src/lib/candidate-display.ts';
import { protocolChain } from '../src/lib/protocol-chain.ts';
import { conversionCountCells, timelineProtocolPair } from '../src/features/runtime/probe-display.ts';
import {
  attemptConverted,
  attemptDiagnosticCode,
  attemptProtocolInputs,
  diagnosticCodeLabelKey,
} from '../src/features/requests/attempt-display.ts';

// M3 Wave B (docs/plan-m3.md §6.2/§7): conversion, diagnostic, strategy and probe display
// contracts. Pure helpers are imported directly; locale files are read as data so these tests
// fail when a new reason/diagnostic code or UI copy drifts between zh-CN and en-US.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function locale(language: string, namespace: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, `${namespace}.json`), 'utf8'));
}

const DIAGNOSTIC_CODES = [
  'request_conversion_media_unsupported',
  'request_conversion_failed',
  'request_conversion_reasoning_unsupported',
  'request_conversion_tool_arguments_invalid',
  'request_conversion_cache_usage_unrepresentable',
  'request_conversion_terminal_state_unsupported',
  'request_conversion_unsupported_semantics',
  'request_conversion_invalid_request',
  'request_conversion_invalid_response',
  'upstream_response_conversion_failed',
  'upstream_response_conversion_unsupported_reasoning',
  'upstream_response_conversion_invalid_tool_arguments',
  'upstream_response_conversion_cache_usage_unrepresentable',
  'upstream_response_conversion_terminal_state_unsupported',
  'upstream_response_conversion_unsupported_semantics',
  'upstream_response_conversion_invalid_response',
];

test('protocolChain keeps native pairs unmarked and flags cross-protocol pairs', () => {
  assert.equal(protocolChain('', 'chat'), null);
  assert.equal(protocolChain(undefined, undefined), null);
  assert.equal(protocolChain('   ', 'chat'), null);
  assert.deepEqual(protocolChain('chat', 'chat'), {
    client: 'chat',
    upstream: 'chat',
    converted: false,
  });
  assert.deepEqual(protocolChain('messages', 'chat'), {
    client: 'messages',
    upstream: 'chat',
    converted: true,
  });
  // Missing upstream protocol means the request stays on the client protocol.
  assert.deepEqual(protocolChain('messages', ''), {
    client: 'messages',
    upstream: 'messages',
    converted: false,
  });
  assert.deepEqual(protocolChain(' gemini ', 'responses'), {
    client: 'gemini',
    upstream: 'responses',
    converted: true,
  });
});

test('timeline protocol pairs show client → upstream only when both protocols exist', () => {
  assert.equal(timelineProtocolPair({}), null);
  assert.equal(timelineProtocolPair({ clientProtocol: 'messages' }), null);
  assert.equal(timelineProtocolPair({ protocol: 'chat' }), null);
  assert.equal(timelineProtocolPair({ clientProtocol: '  ', protocol: 'chat' }), null);
  assert.deepEqual(timelineProtocolPair({ clientProtocol: 'messages', protocol: 'chat' }), {
    client: 'messages',
    upstream: 'chat',
  });
  // Native events leave clientProtocol empty and render the single protocol label.
  assert.equal(timelineProtocolPair({ protocol: 'chat' }), null);
});

test('conversion probe counts hide a missing block and never fabricate zero', () => {
  assert.equal(conversionCountCells(undefined), null);
  assert.equal(conversionCountCells(null), null);
  assert.deepEqual(conversionCountCells({ total: 4, passed: 2, pending: 1, failed: 1, retry: 0 }), [
    { field: 'total', count: 4 },
    { field: 'passed', count: 2 },
    { field: 'pending', count: 1 },
    { field: 'failed', count: 1 },
    { field: 'retry', count: 0 },
  ]);
  // A real zero stays zero; an omitted field is unknown ("—"), never zero.
  const partial = conversionCountCells({ total: 0, passed: 0 });
  assert.deepEqual(partial, [
    { field: 'total', count: 0 },
    { field: 'passed', count: 0 },
    { field: 'pending', count: null },
    { field: 'failed', count: null },
    { field: 'retry', count: null },
  ]);
  const invalid = conversionCountCells({ total: Number.NaN, passed: Number.POSITIVE_INFINITY });
  assert.deepEqual(
    invalid?.map((cell) => cell.count),
    [null, null, null, null, null],
  );
});

test('attempt converted flag and diagnostic code stay absent unless explicitly present', () => {
  assert.equal(attemptConverted(undefined), false);
  assert.equal(attemptConverted({}), false);
  assert.equal(attemptConverted({ converted: false }), false);
  assert.equal(attemptConverted({ converted: true }), true);

  assert.equal(attemptDiagnosticCode(undefined), null);
  assert.equal(attemptDiagnosticCode({}), null);
  assert.equal(attemptDiagnosticCode({ diagnosticCode: '   ' }), null);
  assert.equal(
    attemptDiagnosticCode({ diagnosticCode: ' request_conversion_media_unsupported ' }),
    'request_conversion_media_unsupported',
  );
  assert.equal(
    diagnosticCodeLabelKey('upstream_response_conversion_failed'),
    'errors:upstream_response_conversion_failed',
  );
});

test('attempt protocol inputs fall back to the request protocol but never invent one', () => {
  assert.equal(attemptProtocolInputs(undefined, undefined), null);
  assert.equal(attemptProtocolInputs({}, ''), null);
  assert.deepEqual(attemptProtocolInputs({ upstreamProtocol: 'chat' }, undefined), {
    client: 'chat',
    upstream: 'chat',
  });
  assert.deepEqual(attemptProtocolInputs({}, 'chat'), { client: 'chat', upstream: 'chat' });
  assert.deepEqual(
    attemptProtocolInputs({ clientProtocol: 'messages', upstreamProtocol: 'chat' }, 'messages'),
    { client: 'messages', upstream: 'chat' },
  );
  assert.deepEqual(attemptProtocolInputs({ clientProtocol: 'messages' }, 'chat'), {
    client: 'messages',
    upstream: 'messages',
  });
  assert.deepEqual(
    attemptProtocolInputs({ clientProtocol: '  ', upstreamProtocol: 'chat' }, 'responses'),
    { client: 'responses', upstream: 'chat' },
  );
});

test('candidate success rate is optional; a real zero is preserved', () => {
  assert.equal(candidateRate(undefined), null);
  assert.equal(candidateRate({}), null);
  assert.equal(candidateRate({ successRate: Number.NaN }), null);
  assert.deepEqual(candidateRate({ successRate: 0.95, samples: 12 }), {
    successRate: 0.95,
    samples: 12,
  });
  assert.deepEqual(candidateRate({ successRate: 0 }), { successRate: 0, samples: null });
  assert.deepEqual(candidateRate({ successRate: 0.9, samples: 0 }), {
    successRate: 0.9,
    samples: 0,
  });
});

test('new cost_first reason codes are localized in zh-CN and en-US', () => {
  const zh = locale('zh-CN', 'status').reason;
  const en = locale('en-US', 'status').reason;
  for (const code of ['cost_requires_known_price', 'cost_reliability_below_floor']) {
    assert.equal(typeof zh[code], 'string', `zh-CN status.reason.${code}`);
    assert.equal(typeof en[code], 'string', `en-US status.reason.${code}`);
    assert.ok(zh[code].trim().length > 0, `zh-CN status.reason.${code} is empty`);
    assert.ok(en[code].trim().length > 0, `en-US status.reason.${code} is empty`);
    assert.notEqual(zh[code], en[code], `${code} was not translated`);
  }
});

test('route settings drop the stale conversion limit and describe all six strategies', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const routing = locale(language, 'routing');
    assert.equal(
      'm0LimitConversion' in routing.settings,
      false,
      `${language} still ships m0LimitConversion`,
    );
    assert.equal(
      'strategyLimitedOption' in routing.settings,
      false,
      `${language} still ships strategyLimitedOption`,
    );
    assert.equal(
      'strategyLimited' in routing.routes,
      false,
      `${language} still ships routes.strategyLimited`,
    );
    const conversionHint: string = routing.settings.conversionHint;
    assert.ok(conversionHint.length > 0);
    assert.equal(/M0|GAP-M0|尚未实现|not implemented|no effect/i.test(conversionHint), false);
    const strategyHint: string = routing.settings.strategyHint;
    assert.ok(strategyHint.length > 0);
    assert.equal(/GAP-M0|受限|limited/i.test(strategyHint), false);
    for (const key of ['conversionHint', 'bodyHint', 'successRate', 'successRateHint']) {
      assert.equal(typeof routing.preview[key], 'string', `${language} routing.preview.${key}`);
      assert.ok(routing.preview[key].trim().length > 0);
    }
  }
});

test('route UI files no longer reference the removed conversion limit or limited strategies', () => {
  const files = [
    'features/routing/RouteSettingsForm.tsx',
    'features/routing/RouteDrawer.tsx',
    'features/routing/RoutingPage.tsx',
    'features/routing/routing-utils.ts',
  ];
  for (const relative of files) {
    const content = readFileSync(join(srcRoot, relative), 'utf8');
    for (const stale of ['m0LimitConversion', 'strategyLimited', 'limitedStrategy', 'LIMITED_STRATEGIES']) {
      assert.equal(content.includes(stale), false, `${relative} still references ${stale}`);
    }
  }
});

test('runtime conversion overview and timeline copy exist in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const runtime = locale(language, 'runtime');
    for (const key of ['conversionTitle', 'conversionTotal']) {
      assert.equal(typeof runtime.overview[key], 'string', `${language} runtime.overview.${key}`);
      assert.ok(runtime.overview[key].trim().length > 0);
    }
    const chain: string = runtime.timeline.protocolChain;
    assert.ok(chain.includes('{{client}}') && chain.includes('{{upstream}}'), `${language} chain`);
    assert.ok(chain.includes('→'), `${language} protocol chain arrow`);
  }
});

test('traffic request detail shows converted and diagnostic copy in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const traffic = locale(language, 'traffic');
    assert.equal(typeof traffic.requests.detail.protocolChain, 'string');
    for (const key of ['diagnosticCode', 'diagnosticHint']) {
      const value = traffic.requests.detail.attempt[key];
      assert.equal(typeof value, 'string', `${language} traffic...attempt.${key}`);
      assert.ok(value.trim().length > 0);
    }
    const rateHint: string = traffic.requests.detail.candidate.successRateHint;
    assert.ok(rateHint.includes('{{rate}}') && rateHint.includes('{{samples}}'));
  }
});

test('gateway conversion diagnostic codes are localized in the errors namespace', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const errors = locale(language, 'errors');
    for (const code of DIAGNOSTIC_CODES) {
      const value = errors[code];
      assert.equal(typeof value, 'string', `${language} errors.${code}`);
      assert.ok(value.trim().length > 0, `${language} errors.${code} is empty`);
    }
  }
  const zh = locale('zh-CN', 'errors');
  const en = locale('en-US', 'errors');
  for (const code of DIAGNOSTIC_CODES) {
    assert.notEqual(zh[code], en[code], `${code} was not translated`);
  }
});
