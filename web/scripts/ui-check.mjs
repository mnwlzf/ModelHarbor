import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const src = join(root, 'src');
const registryPath = join(src, 'app', 'ui-kit.ts');
const { APP_SHELL, ROUTE_KITS } = await import(pathToFileURL(registryPath).href);

const errors = [];
const ANTD = /\bfrom\s+['"](?:antd|@ant-design\/pro-components)['"]/g;
const HEROUI = /\bfrom\s+['"]@heroui\/react['"]/g;

function listFiles(dir, collected = []) {
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) listFiles(path, collected);
    else collected.push(path);
  }
  return collected;
}

function findEntry(fileWithoutExtension) {
  for (const suffix of ['.tsx', '.ts']) {
    const candidate = join(src, `${fileWithoutExtension}${suffix}`);
    if (existsSync(candidate)) return candidate;
  }
  return null;
}

function scanImports(files) {
  const result = { antd: false, heroui: false, files: [] };
  for (const file of files.filter((path) => /\.(ts|tsx)$/.test(path))) {
    const content = readFileSync(file, 'utf8');
    const hasAntd = [...content.matchAll(ANTD)].length > 0;
    const hasHero = [...content.matchAll(HEROUI)].length > 0;
    if (hasAntd && hasHero) {
      errors.push(`${relative(root, file)} imports both antd and @heroui/react`);
    }
    if (hasAntd || hasHero) result.files.push(relative(root, file));
    result.antd = result.antd || hasAntd;
    result.heroui = result.heroui || hasHero;
  }
  return result;
}

for (const entry of ROUTE_KITS) {
  const entryFile = findEntry(entry.file);
  if (!entryFile) {
    errors.push(`registry: ${entry.route} points to missing ${entry.file}`);
    continue;
  }
  if (!['antd', 'heroui'].includes(entry.kit)) {
    errors.push(`registry: ${entry.route} has invalid kit ${entry.kit}`);
    continue;
  }
  const directory = dirname(entryFile);
  const files = listFiles(directory);
  const scanned = scanImports(files);
  if (entry.kit === 'antd' && scanned.heroui) {
    errors.push(`${entry.route}: registered antd but imports @heroui/react under ${relative(root, directory)}`);
  }
  if (entry.kit === 'heroui' && scanned.antd) {
    errors.push(`${entry.route}: registered heroui but imports antd under ${relative(root, directory)}`);
  }
  if (entry.kit === 'heroui' && !scanned.heroui) {
    errors.push(`${entry.route}: registered heroui but no @heroui/react import was found`);
  }
}

const shellFile = findEntry(APP_SHELL.file);
if (!shellFile) {
  errors.push(`registry: shell points to missing ${APP_SHELL.file}`);
} else {
  const scanned = scanImports(listFiles(dirname(shellFile)));
  if (scanned.heroui) errors.push('shell must stay on antd only');
}

const registeredFiles = new Set(ROUTE_KITS.map((entry) => entry.file));
const pageFiles = listFiles(join(src, 'features')).filter((path) => /Page\.tsx$/.test(path));
for (const file of pageFiles) {
  const relativeFile = relative(src, file).replaceAll('\\', '/').replace(/\.tsx$/, '');
  if (!registeredFiles.has(relativeFile)) {
    errors.push(`page ${relative(root, file)} is not registered in app/ui-kit.ts`);
  }
}

if (errors.length > 0) {
  console.error(`ui:check: ${errors.length} problem(s)`);
  for (const error of errors) console.error(`  - ${error}`);
  process.exit(1);
}
console.log(
  `ui:check: OK (${ROUTE_KITS.length} routes, ${pageFiles.length} page files, ${ROUTE_KITS.filter((entry) => entry.kit === 'heroui').length} HeroUI route(s))`,
);
