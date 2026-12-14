import { readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const src = join(root, 'src');
const errors = [];

function listFiles(dir, collected = []) {
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) listFiles(path, collected);
    else collected.push(path);
  }
  return collected;
}

function stripComments(content) {
  return content
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/(^|[^:])\/\/.*$/gm, '$1');
}

const files = [...listFiles(src), join(root, 'index.html')];
for (const file of files.filter((path) => /\.(ts|tsx)$/.test(path))) {
  const relativeFile = relative(root, file).replaceAll('\\', '/');
  const raw = readFileSync(file, 'utf8');
  const content = stripComments(raw);

  if (/[\u3400-\u4dbf\u4e00-\u9fff]/.test(content)) {
    errors.push(`${relativeFile}: hardcoded CJK text outside comments/locales`);
  }
  if (/\bstyle\s*=\s*\{/.test(content)) {
    errors.push(`${relativeFile}: inline style is forbidden (FR-FE-002)`);
  }
  if (!relativeFile.startsWith('src/theme/')) {
    if (/#[0-9a-fA-F]{3,8}\b/.test(content)) {
      errors.push(`${relativeFile}: color literal outside theme definitions`);
    }
    if (/\brgba?\(|\bhsla?\(/.test(content)) {
      errors.push(`${relativeFile}: rgb()/hsl() literal outside theme definitions`);
    }
  }
  if (/\b(?:bg|text|border|ring|fill|stroke|from|to|via|shadow|rounded|p|px|py|pt|pb|pl|pr|m|mx|my|mt|mb|ml|mr|w|h|min-w|min-h|max-w|max-h|gap|grid-cols|flex)-\[[^\]\s]+\]/.test(content)) {
    errors.push(`${relativeFile}: Tailwind arbitrary value class is forbidden`);
  }
  if (/\bwindow\.(?:alert|confirm|prompt)\s*\(/.test(content) || /(^|[^\w.])alert\s*\(/m.test(content)) {
    errors.push(`${relativeFile}: native alert() is forbidden; use the page's component library`);
  }
  if (/\bwindow\.confirm\s*\(/.test(content)) {
    errors.push(`${relativeFile}: native confirm() is forbidden; use the page's component library`);
  }
}

const cssFiles = files.filter((path) => path.endsWith('.css'));
for (const file of cssFiles) {
  const relativeFile = relative(root, file).replaceAll('\\', '/');
  if (relativeFile !== 'src/styles.css' && !relativeFile.startsWith('src/theme/')) {
    errors.push(`${relativeFile}: global CSS outside the theme entry is forbidden`);
  }
  const content = readFileSync(file, 'utf8');
  if (content.includes('!important')) errors.push(`${relativeFile}: !important is forbidden`);
  if (!relativeFile.startsWith('src/theme/') && /#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(/.test(content)) {
    errors.push(`${relativeFile}: color literal in global CSS`);
  }
  if (/\.(?:ant|heroui)-/.test(content)) {
    errors.push(`${relativeFile}: component-library internal class selector is forbidden`);
  }
}

// FR-SU-012: the single-user console must not grow multi-tenant language.
const localeRoot = join(src, 'locales');
const forbiddenTerms = /团队|成员|邀请|席位|工作区|组织|空间|协作|\bteams?\b|\bmembers?\b|\binvite(?:s|d|r)?\b|\bseats?\b|\bworkspaces?\b|\borganizations?\b|\bcollaborat(?:e|ion|ive)?\b/i;
for (const file of listFiles(localeRoot).filter((path) => path.endsWith('.json'))) {
  const relativeFile = relative(root, file).replaceAll('\\', '/');
  const content = readFileSync(file, 'utf8');
  if (forbiddenTerms.test(content)) {
    errors.push(`${relativeFile}: forbidden multi-tenant term`);
  }
}

if (errors.length > 0) {
  console.error(`lint:web: ${errors.length} problem(s)`);
  for (const error of errors) console.error(`  - ${error}`);
  process.exit(1);
}
console.log(`lint:web: OK (${files.filter((path) => /\.(ts|tsx)$/.test(path)).length} TS files, ${cssFiles.length} CSS file(s))`);
