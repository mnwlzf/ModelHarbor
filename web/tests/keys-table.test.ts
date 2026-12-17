import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// FR-UI-014: distribution key table follows the compact Metapi-style layout —
// key info, authorization scope grid, quota, last-used, and inline actions.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function locale(language: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, 'keys.json'), 'utf8'));
}

test('distribution key table consolidates scope and quota into compact columns', () => {
  const source = readFileSync(join(srcRoot, 'features/keys/KeysPage.tsx'), 'utf8');
  for (const token of [
    "key: 'name'",
    "key: 'scope'",
    "key: 'quota'",
    "key: 'times'",
    "key: 'actions'",
    'className="mh-key-scope-grid"',
    'className="mh-keys-table-panel"',
    "t('detail.modelScope')",
    "t('detail.sourceScope')",
    "t('detail.visibleModels')",
    "t('detail.rateWindow')",
    "t('table.limits')",
    "t('detail.strategy')",
    "t('detail.neverExpires')",
    "t('table.quota')",
    'scroll={{ x: 1124 }}',
  ]) {
    assert.ok(source.includes(token), `key table missing ${token}`);
  }
  for (const removed of ["key: 'sources'", "key: 'models'", "key: 'limits'", "key: 'budget'", 'scroll={{ x: 1700 }}']) {
    assert.equal(source.includes(removed), false, `key table still has old layout marker ${removed}`);
  }
});

test('distribution key rows open details and keep selection/actions from bubbling', () => {
  const source = readFileSync(join(srcRoot, 'features/keys/KeysPage.tsx'), 'utf8');
  for (const token of [
    'onRow={(key) => ({',
    "role: 'button'",
    "t('table.openDetail'",
    "event.key === 'Enter' || event.key === ' '",
    "target?.closest('button, a, input, label, [role=\"menuitem\"]')",
    'renderCell:',
    'onClick={(event) => event.stopPropagation()}',
    'columnWidth: 44',
  ]) {
    assert.ok(source.includes(token), `key table interaction missing ${token}`);
  }
  const css = readFileSync(join(srcRoot, 'styles.css'), 'utf8');
  for (const token of ['.mh-keys-table-panel', '.mh-keys-row', '.mh-keys-row.is-checked > td', '.mh-key-scope-grid', '.mh-key-scope-label', '.mh-key-prefix']) {
    assert.ok(css.includes(token), `key table style missing ${token}`);
  }
});

test('compact key table labels exist in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const table = locale(language).table;
    for (const key of ['name', 'scope', 'quota', 'limits', 'more', 'openDetail', 'moreActions']) {
      assert.equal(typeof table[key], 'string', `${language}: missing table.${key}`);
      assert.ok(table[key].trim().length > 0, `${language}: empty table.${key}`);
    }
    assert.equal('sources' in table, false, `${language}: obsolete table.sources remains`);
    assert.equal('budget' in table, false, `${language}: obsolete table.budget remains`);
    assert.equal('times' in table, false, `${language}: obsolete table.times remains`);
  }
  assert.equal(locale('zh-CN').table.name, '密钥信息');
  assert.equal(locale('en-US').table.name, 'Key info');
});
