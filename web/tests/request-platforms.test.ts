import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  REQUEST_PLATFORM_DEFS,
  isRequestPlatform,
} from '../src/features/requests/platform-options.ts';

// FR-UI-015: platform filter for request logs — stable platform ids, bilingual labels,
// and URL-driven filter wiring on the request log page.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function traffic(language: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, 'traffic.json'), 'utf8'));
}

test('platform options include DeepSeek, Kimi, Gemini, OpenAI and other common vendors', () => {
  const values = REQUEST_PLATFORM_DEFS.map((item) => item.value);
  for (const required of ['deepseek', 'kimi', 'gemini', 'openai', 'claude', 'qwen', 'glm', 'grok', 'mistral', 'llama', 'doubao', 'minimax', 'other']) {
    assert.ok(values.includes(required), `missing platform ${required}`);
  }
  assert.equal(new Set(values).size, values.length, 'platform ids must be unique');
  assert.equal(values[values.length - 1], 'other');
  for (const value of values) {
    assert.equal(isRequestPlatform(value), true);
    assert.equal(isRequestPlatform(value.toUpperCase()), false);
  }
  assert.equal(isRequestPlatform('unknown-platform'), false);
});

test('platform labels, filter copy and notes exist in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const requests = traffic(language).requests;
    for (const item of REQUEST_PLATFORM_DEFS) {
      const label = requests.platforms[item.value];
      assert.equal(typeof label, 'string', `${language}: missing requests.platforms.${item.value}`);
      assert.ok(label.trim().length > 0, `${language}: empty requests.platforms.${item.value}`);
    }
    for (const key of ['platform', 'platformInvalidTitle', 'platformInvalidDescription']) {
      assert.equal(typeof requests.filters[key], 'string', `${language}: filters.${key}`);
    }
    assert.equal(typeof requests.notes.platform, 'string', `${language}: notes.platform`);
    assert.equal(requests.platforms.other, language === 'zh-CN' ? '其他' : 'Other');
  }
});

test('request log page reads platform from URL, sends it to list and summary, and clears it', () => {
  const source = readFileSync(join(srcRoot, 'features/requests/RequestsPage.tsx'), 'utf8');
  assert.ok(source.includes("searchParams.get('platform')"));
  assert.ok(source.includes('isRequestPlatform(platformRaw)'));
  assert.ok(source.includes('const queryEnabled = !statusInvalid && !platformInvalid'));
  assert.ok(source.includes('enabled: queryEnabled'));
  assert.ok(source.includes('applyFilters({ platform:'));
  assert.ok(source.includes("'platform'"));
  assert.ok(source.includes('platformInvalidDescription'));
  assert.ok(source.includes("t('requests.filters.platform')"));
  assert.ok(source.includes("t('requests.notes.platform')"));
});

test('request log follows the compact reference toolbar, platform column and custom footer', () => {
  const source = readFileSync(join(srcRoot, 'features/requests/RequestsPage.tsx'), 'utf8');
  for (const token of [
    '<Segmented<RequestTimePreset',
    '<Popover',
    'content={advancedFilters}',
    "key: 'platform'",
    'record.data.platform',
    'pagination={false}',
    'mh-log-table-footer',
    '<InputNumber',
    'goToPage(safePage - 1)',
    'goToPage(safePage + 1)',
    "t('requests.footer.pageIndicator'",
  ]) {
    assert.ok(source.includes(token), `request log page missing ${token}`);
  }
  assert.equal(source.includes("key: 'actions'"), false, 'reference table has no standalone action column');
  for (const language of ['zh-CN', 'en-US']) {
    const requests = traffic(language).requests;
    for (const key of [
      'allStatuses',
      'allPlatforms',
      'filter',
      'filterActive',
      'timeYesterday',
      'time30d',
      'timeMonth',
      'timePresetAll',
    ]) {
      assert.equal(typeof requests.filters[key], 'string', `${language}: filters.${key}`);
    }
    for (const key of ['count', 'countHint']) {
      assert.equal(typeof requests.toolbar[key], 'string', `${language}: toolbar.${key}`);
    }
    for (const key of ['summary', 'empty', 'prev', 'next', 'pageIndicator', 'jumpPrefix', 'jumpSuffix']) {
      assert.equal(typeof requests.footer[key], 'string', `${language}: footer.${key}`);
    }
    assert.equal(typeof requests.table.platform, 'string', `${language}: table.platform`);
  }
});
