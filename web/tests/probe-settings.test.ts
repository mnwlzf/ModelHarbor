import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// FR-POOL-038/039: probe strategy tab contracts — dictionary alignment, endpoints,
// and the frontend red lines for the card and the settings page.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function locale(language: string, namespace: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, `${namespace}.json`), 'utf8'));
}

function stripComments(content: string): string {
  return content.replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|[^:])\/\/.*$/gm, '$1');
}

function flatten(value: unknown, prefix = '', out: string[] = []): string[] {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      flatten(item, prefix ? `${prefix}.${key}` : key, out);
    }
  } else if (prefix) {
    out.push(prefix);
  }
  return out;
}

const FIELD_KEYS = [
  'trafficDelayMinutes',
  'firstEnabled',
  'firstIntervalSeconds',
  'firstConcurrency',
  'firstTimeoutSeconds',
  'firstSiteRatePerMinute',
  'firstSiteRatePerHour',
  'firstKeyDailyLimit',
  'firstQueueTtlHours',
  'firstMaxAttempts',
  'firstRetryDelayMinutes',
  'firstMaxOutputTokens',
  'firstValidityHours',
];

test('both languages ship the tabs and probe keys with identical key sets', () => {
  const sets = new Map<string, string[]>();
  for (const language of ['zh-CN', 'en-US']) {
    const settings = locale(language, 'settings');
    assert.ok(settings.tabs && typeof settings.tabs === 'object', `${language}: missing settings.tabs`);
    for (const key of ['general', 'probe', 'profit']) {
      assert.equal(typeof settings.tabs[key], 'string', `${language}: settings.tabs.${key}`);
      assert.ok(settings.tabs[key].trim().length > 0, `${language}: empty settings.tabs.${key}`);
    }
    assert.ok(settings.probe && typeof settings.probe === 'object', `${language}: missing settings.probe`);

    const expected: string[] = ['tabs.general', 'tabs.probe', 'tabs.profit'];
    for (const key of FIELD_KEYS) {
      expected.push(`probe.fields.${key}.label`, `probe.fields.${key}.help`);
    }
    expected.push(
      'probe.active.title',
      'probe.active.description',
      'probe.first.title',
      'probe.first.description',
      'probe.unit.seconds',
      'probe.unit.minutes',
      'probe.unit.hours',
      'probe.unit.times',
      'probe.unit.tokens',
      'probe.unit.concurrency',
      'probe.hourlyBelowMinute',
      'probe.save',
      'probe.saveSuccess',
      'probe.saveFailed',
    );
    const actual = flatten({ tabs: settings.tabs, probe: settings.probe }).sort();
    assert.deepEqual(actual, [...expected].sort(), `${language}: probe/tabs key set mismatch`);

    for (const key of expected) {
      const [group, ...rest] = key.split('.');
      let value: any = settings[group];
      for (const part of rest) value = value?.[part];
      assert.equal(typeof value, 'string', `${language}: ${key} must be a string`);
      assert.ok(value.trim().length > 0, `${language}: ${key} must not be empty`);
    }

    const english = language === 'en-US';
    if (english) {
      const raw = JSON.stringify({ tabs: settings.tabs, probe: settings.probe });
      assert.equal(/[\u3400-\u4dbf\u4e00-\u9fff]/.test(raw), false, 'en-US probe copy must not contain CJK');
    }
    sets.set(language, actual);
  }
  assert.deepEqual(sets.get('zh-CN'), sets.get('en-US'));
});

test('the probe error code is localized in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const errors = locale(language, 'errors');
    assert.equal(typeof errors.invalid_probe_settings, 'string', `${language}: errors.invalid_probe_settings`);
    assert.ok(errors.invalid_probe_settings.trim().length > 0, `${language}: empty errors.invalid_probe_settings`);
  }
});

test('types and endpoints declare the probe settings contract', () => {
  const types = readFileSync(join(srcRoot, 'api/types.ts'), 'utf8');
  assert.match(types, /export interface ProbeSettings \{/);
  for (const field of FIELD_KEYS) {
    assert.match(types, new RegExp(`\\b${field}:`), `types.ts missing ${field}`);
  }

  const endpoints = readFileSync(join(srcRoot, 'api/endpoints.ts'), 'utf8');
  assert.ok(endpoints.includes('probeSettings:'), 'endpoints.ts missing probeSettings');
  assert.ok(endpoints.includes('updateProbeSettings:'), 'endpoints.ts missing updateProbeSettings');
  const lines = endpoints.split('\n').filter((line) => line.includes('/settings/probe'));
  assert.equal(lines.length, 2, 'expected exactly two /settings/probe endpoint lines');
  assert.ok(
    lines.some((line) => line.includes('get<ProbeSettings>')),
    'GET must return ProbeSettings',
  );
  assert.ok(
    endpoints.includes('updateProbeSettings: (input: Partial<ProbeSettings>)'),
    'PUT must accept a partial ProbeSettings',
  );
});

test('the card and the settings page follow the antd red lines', () => {
  for (const relative of [
    'features/settings/ProbeSettingsCard.tsx',
    'features/settings/SettingsPage.tsx',
  ]) {
    const content = stripComments(readFileSync(join(srcRoot, relative), 'utf8'));
    assert.ok(/from 'antd'/.test(content), `${relative} should compose antd components`);
    assert.equal(/@heroui\/react/.test(content), false, `${relative} must not import a second UI library`);
    assert.equal(/[\u3400-\u4dbf\u4e00-\u9fff]/.test(content), false, `${relative} hardcodes CJK`);
    assert.equal(/\bwindow\.(?:alert|confirm|prompt)\(/.test(content), false, `${relative} uses a native dialog`);
  }

  const card = stripComments(readFileSync(join(srcRoot, 'features/settings/ProbeSettingsCard.tsx'), 'utf8'));
  for (const call of ['api.probeSettings', 'api.updateProbeSettings']) {
    assert.ok(card.includes(call), `card missing ${call}`);
  }
  assert.ok(card.includes("['settings', 'probe']"), 'card must use the settings/probe query key');
  assert.ok(card.includes('App.useApp()'), 'feedback must come from App.useApp');
  assert.ok(card.includes('Skeleton'), 'card must render a loading skeleton');
  assert.ok(card.includes('Empty'), 'card must render an empty state');
  assert.ok(card.includes('SettingsErrorAlert'), 'card must render the shared error alert');
  assert.ok(card.includes('Switch'), 'firstEnabled must use a Switch');
  assert.ok(card.includes('firstSiteRatePerMinute'), 'hourly limit must validate against the per-minute limit');
});

test('the settings page mounts probe and profit cards on their URL-backed tabs', () => {
  const page = stripComments(readFileSync(join(srcRoot, 'features/settings/SettingsPage.tsx'), 'utf8'));
  assert.match(page, /import \{ ProbeSettingsCard \} from '\.\/ProbeSettingsCard';/);
  assert.ok(page.includes('<ProbeSettingsCard />'), 'page must mount the probe card');
  assert.ok(page.includes('useSearchParams'), 'the tab must live in the URL');
  assert.ok(page.includes('{ replace: true }'), 'tab switches must replace the history entry');
  assert.ok(page.includes("const GENERAL_TAB = 'general';"), 'general tab key');
  assert.ok(page.includes("const PROBE_TAB = 'probe';"), 'probe tab key');
  assert.ok(page.includes("const PROFIT_TAB = 'profit';"), 'profit tab key');
  assert.ok(page.includes('<ProfitSettingsCard />'), 'profit settings tab must mount its card');
  assert.ok(page.includes('<Tabs'), 'page must use antd Tabs');
  // The general tab keeps every existing card in order.
  const order = ['<GatewaySettingsCard />', '<SchedulerCard />', '<ModelMappingsCard />', '<AppearanceCard />', '<AboutCard />', '<DangerZoneCard />'];
  let cursor = -1;
  for (const card of order) {
    const index = page.indexOf(card);
    assert.ok(index > cursor, `${card} must stay in order`);
    cursor = index;
  }
});
