import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  MODEL_MAPPINGS_QUERY_KEY,
  isBlankMappingName,
  mappingInvalidationKeys,
  modelMappingPayload,
  trimMappingName,
} from '../src/features/settings/model-mapping-utils.ts';

// FR-POOL-036/037: model name mappings card contracts — trimmed form input, cache
// invalidation, localized copy and the frontend red lines.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function locale(language: string, namespace: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, `${namespace}.json`), 'utf8'));
}

function stripComments(content: string): string {
  return content.replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|[^:])\/\/.*$/gm, '$1');
}

test('mapping form trims both sides and rejects whitespace-only names', () => {
  assert.equal(trimMappingName('  DeepSeek-v4.1-flash \t'), 'DeepSeek-v4.1-flash');
  assert.equal(trimMappingName('  deepseek-v4.1-flash  '), 'deepseek-v4.1-flash');
  assert.equal(trimMappingName(undefined), '');
  assert.equal(trimMappingName(null), '');

  assert.equal(isBlankMappingName(''), true);
  assert.equal(isBlankMappingName(' \t\n '), true);
  assert.equal(isBlankMappingName(undefined), true);
  assert.equal(isBlankMappingName(null), true);
  assert.equal(isBlankMappingName('  alias  '), false);

  assert.deepEqual(
    modelMappingPayload({ alias: '  Old-AliaS  ', target: '  DeepSeek-v4.1-flash  ' }),
    { alias: 'Old-AliaS', target: 'DeepSeek-v4.1-flash' },
  );
});

test('a mapping write invalidates the list and every route/pool-derived surface', () => {
  assert.deepEqual([...MODEL_MAPPINGS_QUERY_KEY], ['model-mappings']);
  const keys = mappingInvalidationKeys().map((key) => [...key]);
  assert.deepEqual(keys[0], ['model-mappings']);
  for (const required of [['routes'], ['model-pools'], ['routing'], ['keys']]) {
    assert.ok(
      keys.some((key) => JSON.stringify(key) === JSON.stringify(required)),
      `missing invalidation ${required.join('/')}`,
    );
  }
});

test('mapping copy exists in both languages and explains normalization, chaining, upstream and merge', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const mappings = locale(language, 'settings').mappings;
    assert.ok(mappings && typeof mappings === 'object', `${language}: missing settings.mappings`);
    for (const key of [
      'title',
      'description',
      'rulesTitle',
      'ruleNormalize',
      'ruleChaining',
      'ruleUpstream',
      'ruleMerge',
      'ruleLedger',
      'createAction',
      'empty',
      'createSuccess',
      'updateSuccess',
      'deleteSuccess',
      'saveFailed',
      'deleteConfirmTitle',
      'deleteConfirmDescription',
    ]) {
      assert.equal(typeof mappings[key], 'string', `${language}: settings.mappings.${key}`);
      assert.ok(mappings[key].trim().length > 0, `${language}: empty settings.mappings.${key}`);
    }
    for (const key of ['alias', 'target']) {
      assert.equal(typeof mappings.columns[key], 'string', `${language}: mappings.columns.${key}`);
      assert.ok(mappings.columns[key].trim().length > 0, `${language}: empty mappings.columns.${key}`);
    }
    for (const key of [
      'createTitle',
      'editTitle',
      'aliasLabel',
      'aliasHelp',
      'aliasPlaceholder',
      'aliasRequired',
      'targetLabel',
      'targetHelp',
      'targetPlaceholder',
      'targetRequired',
    ]) {
      assert.equal(typeof mappings.form[key], 'string', `${language}: mappings.form.${key}`);
      assert.ok(mappings.form[key].trim().length > 0, `${language}: empty mappings.form.${key}`);
    }
    const normalize: string = mappings.ruleNormalize;
    assert.ok(
      normalize.includes('DeepSeek-v4.1-flash') && normalize.includes('deepseek-v4.1-flash'),
      `${language}: normalization example must name both casings`,
    );
    assert.ok(mappings.ruleChaining.includes('→'), `${language}: mapping copy should show alias → target`);
    assert.ok(
      mappings.deleteConfirmDescription.includes('{{alias}}') &&
        mappings.deleteConfirmDescription.includes('{{target}}'),
      `${language}: delete confirmation must interpolate both names`,
    );
  }
});

test('model mapping error codes are localized in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const errors = locale(language, 'errors');
    for (const code of ['invalid_model_mapping', 'duplicate_model_mapping', 'model_mapping_not_found']) {
      assert.equal(typeof errors[code], 'string', `${language}: missing errors.${code}`);
      assert.ok(errors[code].trim().length > 0, `${language}: empty errors.${code}`);
    }
  }
});

test('types and endpoints declare the four model mapping operations', () => {
  const types = readFileSync(join(srcRoot, 'api/types.ts'), 'utf8');
  assert.match(types, /export interface ModelNameMapping \{/);
  assert.match(types, /export interface ModelNameMappingList \{/);
  assert.match(
    types,
    /export interface ModelNameMappingList \{[\s\S]*?items: ModelNameMapping\[\];[\s\S]*?total: number;/,
  );

  const endpoints = readFileSync(join(srcRoot, 'api/endpoints.ts'), 'utf8');
  for (const helper of ['modelMappings:', 'createModelMapping:', 'updateModelMapping:', 'deleteModelMapping:']) {
    assert.ok(endpoints.includes(helper), `endpoints.ts missing ${helper}`);
  }
  const mappingLines = endpoints
    .split('\n')
    .filter((line) => line.includes('/model-mappings'));
  assert.equal(mappingLines.length, 4, 'expected list/create/update/delete endpoint lines');
  assert.equal(
    mappingLines.filter((line) => line.includes('`${ADMIN}/model-mappings/${id}`')).length,
    2,
    'update and delete must target /model-mappings/{id}',
  );
});

test('settings page mounts the mapping card and the card follows the antd red lines', () => {
  const page = readFileSync(join(srcRoot, 'features/settings/SettingsPage.tsx'), 'utf8');
  assert.match(page, /import \{ ModelMappingsCard \} from '\.\/ModelMappingsCard';/);
  assert.ok(page.includes('<SchedulerCard />'));
  assert.ok(page.includes('<ModelMappingsCard />'));

  const relative = 'features/settings/ModelMappingsCard.tsx';
  const content = stripComments(readFileSync(join(srcRoot, relative), 'utf8'));
  assert.ok(/from 'antd'/.test(content), 'card should compose antd components');
  assert.equal(/@heroui\/react/.test(content), false, 'card must not import a second UI library');
  assert.equal(/[\u3400-\u4dbf\u4e00-\u9fff]/.test(content), false, 'card hardcodes CJK');
  assert.equal(/\bstyle\s*=\s*\{/.test(content), false, 'card uses inline style');
  assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(content), false, 'card uses a color literal');
  assert.equal(/\bwindow\.(?:alert|confirm|prompt)\(/.test(content), false, 'card uses a native dialog');
  for (const call of [
    'api.modelMappings',
    'api.createModelMapping',
    'api.updateModelMapping',
    'api.deleteModelMapping',
  ]) {
    assert.ok(content.includes(call), `card missing ${call}`);
  }
  assert.ok(content.includes('MODEL_MAPPINGS_QUERY_KEY'), 'list query must use the shared key');
  assert.ok(content.includes('mappingInvalidationKeys()'), 'mutations must invalidate derived surfaces');
  assert.ok(content.includes('App.useApp()'), 'feedback must come from App.useApp');
  assert.ok(content.includes('Popconfirm'), 'delete must be confirmed');
});
