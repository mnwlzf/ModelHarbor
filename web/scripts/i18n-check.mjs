import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const src = join(root, 'src');
const locales = join(src, 'locales');

function readJson(path) {
  return JSON.parse(readFileSync(path, 'utf8'));
}

function flatten(value, prefix = '', out = new Set()) {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    for (const [key, item] of Object.entries(value)) {
      flatten(item, prefix ? `${prefix}.${key}` : key, out);
    }
  } else if (prefix) {
    out.add(prefix);
  }
  return out;
}

function listFiles(dir, predicate, collected = []) {
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) {
      listFiles(path, predicate, collected);
    } else if (predicate(path)) {
      collected.push(path);
    }
  }
  return collected;
}

const languageDirs = readdirSync(locales).filter((name) => statSync(join(locales, name)).isDirectory());
const dictionaries = new Map();
for (const language of languageDirs) {
  const namespaceMap = new Map();
  for (const file of readdirSync(join(locales, language)).filter((name) => name.endsWith('.json'))) {
    const namespace = file.replace(/\.json$/, '');
    namespaceMap.set(namespace, readJson(join(locales, language, file)));
  }
  dictionaries.set(language, namespaceMap);
}

const errors = [];
const referenceLanguage = 'zh-CN';
const reference = dictionaries.get(referenceLanguage);
if (!reference) {
  console.error('i18n:check: missing reference language zh-CN');
  process.exit(1);
}

for (const [language, namespaces] of dictionaries) {
  const refNamespaces = [...reference.keys()].sort();
  const ownNamespaces = [...namespaces.keys()].sort();
  if (refNamespaces.join(',') !== ownNamespaces.join(',')) {
    errors.push(`${language}: namespaces differ from zh-CN (${ownNamespaces.join(', ')} vs ${refNamespaces.join(', ')})`);
  }
  for (const [namespace, expected] of reference.entries()) {
    if (!namespaces.has(namespace)) continue;
    const expectedKeys = flatten(expected);
    const actualKeys = flatten(namespaces.get(namespace));
    for (const key of expectedKeys) {
      if (!actualKeys.has(key)) errors.push(`${language}/${namespace}: missing key ${key}`);
    }
    for (const key of actualKeys) {
      if (!expectedKeys.has(key)) errors.push(`${language}/${namespace}: extra key ${key}`);
    }
  }
}

// Every stable error code in MH-SPEC-10 §5 must be localizable.
const spec = readFileSync(resolve(root, '..', 'docs', '10-数据与接口规格.md'), 'utf8');
const start = spec.indexOf('### 5.1');
const end = spec.indexOf('### 5.3');
const specSection = spec.slice(start, end);
const specCodes = new Set(
  [...specSection.matchAll(/`([a-z][a-z0-9_]+)`/g)].map((match) => match[1]),
);
for (const language of languageDirs) {
  const errorKeys = flatten(dictionaries.get(language).get('errors') ?? {});
  for (const code of specCodes) {
    if (!errorKeys.has(code)) errors.push(`${language}/errors: missing error code ${code}`);
  }
}

// Verify literal t() references. Unqualified keys resolve to the file's first useTranslation namespace.
const sourceFiles = listFiles(src, (path) => /\.(ts|tsx)$/.test(path) && !path.includes(`${join('src', 'locales')}`));
const knownKeys = new Set();
for (const [namespace, dictionary] of reference.entries()) {
  for (const key of flatten(dictionary)) knownKeys.add(`${namespace}:${key}`);
}
const usedKeys = new Set();
for (const file of sourceFiles) {
  const content = readFileSync(file, 'utf8');
  const nsMatch = content.match(/useTranslation(?:<[^>]*>)?\(\s*(?:\[\s*)?['"]([^'"]+)['"]/);
  const namespace = nsMatch?.[1] ?? null;
  for (const match of content.matchAll(/(?<![\w.])t\(\s*['"]([^'"]+)['"]/g)) {
    const raw = match[1];
    let ns = namespace;
    let key = raw;
    if (raw.includes(':')) {
      [ns, key] = raw.split(':', 2);
    }
    if (!ns) continue;
    usedKeys.add(`${ns}:${key}`);
  }
  for (const match of content.matchAll(/i18n\.t\(\s*['"]([^'"]+)['"]/g)) {
    const raw = match[1];
    if (raw.includes(':')) {
      usedKeys.add(raw);
    } else {
      usedKeys.add(`common:${raw}`);
    }
  }
  // Conditional keys (t(cond ? 'a.b' : 'a.c')) are still literal references.
  for (const match of content.matchAll(/(['"])([A-Za-z0-9_.-]+)\1/g)) {
    const literal = match[2];
    if (literal.includes(':')) {
      if (knownKeys.has(literal)) usedKeys.add(literal);
    } else if (namespace && knownKeys.has(`${namespace}:${literal}`)) {
      usedKeys.add(`${namespace}:${literal}`);
    }
  }
}

// Preset names are stored as design data and resolved dynamically by src/app/theme.tsx.
const presetDirectory = join(src, 'theme', 'presets');
if (existsSync(presetDirectory)) {
  for (const file of readdirSync(presetDirectory).filter((name) => name.endsWith('.json'))) {
    const preset = readJson(join(presetDirectory, file));
    if (typeof preset.name === 'string') usedKeys.add(`common:${preset.name}`);
  }
}

const has = (ns, key) => flatten(reference.get(ns) ?? {}).has(key);
for (const used of usedKeys) {
  const [ns, ...rest] = used.split(':');
  const key = rest.join(':');
  if (!has(ns, key)) errors.push(`source: referenced missing key ${ns}:${key}`);
}

// Code references dynamic dictionaries for these namespaces; they are considered used.
const dynamicNamespaces = new Set(['status', 'errors']);
const unused = [];
for (const [ns, dictionary] of reference.entries()) {
  if (dynamicNamespaces.has(ns)) continue;
  for (const key of flatten(dictionary)) {
    if (!usedKeys.has(`${ns}:${key}`)) unused.push(`${ns}:${key}`);
  }
}
const unusedCount = unused.length;
const unusedThreshold = 30;
if (unusedCount > unusedThreshold) {
  errors.push(`unused keys: ${unusedCount} exceeds threshold ${unusedThreshold} (${unused.slice(0, 80).join(', ')})`);
}

if (errors.length > 0) {
  console.error(`i18n:check: ${errors.length} problem(s)`);
  for (const error of errors.slice(0, 80)) console.error(`  - ${error}`);
  if (errors.length > 80) console.error(`  ... and ${errors.length - 80} more`);
  process.exit(1);
}
console.log(
  `i18n:check: OK (${languageDirs.length} languages, ${reference.size} namespaces, ${specCodes.size} error codes, ${usedKeys.size} literal references, ${unusedCount} unused keys, threshold ${unusedThreshold})`,
);
