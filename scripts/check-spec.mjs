#!/usr/bin/env node
// 规格守卫（与语言/框架无关）：保证 docs/ 里的规格"自洽、可达、被覆盖"。
//
// 为什么用 Node 而不是构建工具插件：它不依赖你最终选的技术栈，
// 在仓库初始化、还没写一行业务代码时就能跑；接进 CI 只要一行。
//
// 用法：
//   node scripts/check-spec.mjs            # 检查
//   node scripts/check-spec.mjs --strict   # 警告也算失败
//   node scripts/check-spec.mjs --code src # 额外检查源码注释里引用的需求编号
//
// 规则（E=错误，W=警告）：
//   E1 docs/ 分册齐全（README + 01~17）
//   E2 需求编号唯一（同一编号只允许定义一次）
//   E3 源码引用的需求编号必须存在（--code 时启用）
//   E4 文档内的相对 Markdown 链接必须可解析
//   W1 追踪矩阵是否覆盖每条需求（允许 FR-UP-001~010、FR-UP-009/011 这类合并写法）
//   W2 尚未被源码引用的需求条数（提示，用于逐步收敛）

import { readdirSync, readFileSync, statSync, existsSync } from 'node:fs';
import { join, dirname, relative, extname, resolve } from 'node:path';

const args = process.argv.slice(2);
const strict = args.includes('--strict');
const codeIdx = args.indexOf('--code');
const codeRoot = codeIdx >= 0 ? args[codeIdx + 1] : null;

const root = process.cwd();
const docsDir = join(root, 'docs');

const RE_DEF = /^#{2,4}\s+((?:FR|NFR)-[A-Z0-9]+-\d{3})\b/gm;
const RE_REF = /\b((?:FR|NFR)-[A-Z0-9]+-\d{3})\b/g;
const RE_LINK = /\]\(([^)#\s]+\.md)(?:#[^)]*)?\)/g;
const RE_RANGE = /((?:FR|NFR)-[A-Z0-9]+-)(\d{3})\s*[~～]\s*(\d{3})\b/g;
const RE_COMPOUND = /((?:FR|NFR)-[A-Z0-9]+-)(\d{3}(?:\s*[/,、]\s*\d{3})+)\b/g;
const RE_ID = /^((?:FR|NFR)-[A-Z0-9]+-)(\d{3})$/;

const errors = [];
const warns = [];
const infos = [];
const fail = (rule, msg) => errors.push(`${rule} ${msg}`);
const warn = (rule, msg) => warns.push(`${rule} ${msg}`);

const read = (p) => readFileSync(p, 'utf8');
const num = (s) => Number.parseInt(s, 10);

// ---------- 载入文档 ----------
if (!existsSync(docsDir)) {
  console.error(`E1 缺少规格目录 ${relative(root, docsDir)}`);
  process.exit(1);
}
const docFiles = readdirSync(docsDir).filter((n) => n.endsWith('.md')).sort();
const docs = new Map(docFiles.map((n) => [n, read(join(docsDir, n))]));

// ---------- E1 分册齐全 ----------
const expected = ['README', '01', '02', '03', '04', '05', '06', '07', '08', '09', '10', '11', '12', '13', '14', '15', '16', '17'];
for (const p of expected) {
  const hit = docFiles.some((n) => n === `${p}.md` || n.startsWith(`${p}-`));
  if (!hit) fail('E1', `缺少分册 ${p}（docs/）`);
}

// ---------- E2 编号唯一 ----------
const defs = new Map(); // id -> ["file:line", ...]
for (const [name, text] of docs) {
  const lines = text.split('\n');
  lines.forEach((line, i) => {
    const m = line.match(/^#{2,4}\s+((?:FR|NFR)-[A-Z0-9]+-\d{3})\b/);
    if (!m) return;
    if (!defs.has(m[1])) defs.set(m[1], []);
    defs.get(m[1]).push(`${name}:${i + 1}`);
  });
}
for (const [id, places] of defs) {
  if (places.length > 1) fail('E2', `编号重复定义 ${id}：${places.join(' / ')}`);
}

// ---------- E4 链接可达 ----------
for (const [name, text] of docs) {
  for (const m of text.matchAll(RE_LINK)) {
    const target = resolve(dirname(join(docsDir, name)), m[1]);
    if (!existsSync(target)) fail('E4', `链接失效 ${name} -> ${m[1]}`);
  }
}
const rootDocs = readdirSync(root).filter((n) => n.endsWith('.md'));
for (const name of rootDocs) {
  for (const m of read(join(root, name)).matchAll(RE_LINK)) {
    if (/^[a-z]+:\/\//i.test(m[1])) continue;
    if (!existsSync(resolve(root, m[1]))) fail('E4', `链接失效 ${name} -> ${m[1]}`);
  }
}

// ---------- E3 源码引用 ----------
const refs = new Map();
if (codeRoot) {
  const dir = resolve(root, codeRoot);
  const exts = new Set(['.go', '.ts', '.tsx', '.js', '.jsx', '.mjs', '.py', '.rs', '.java', '.kt', '.cs', '.vue', '.svelte']);
  const skip = new Set(['node_modules', 'dist', 'build', '.git', 'vendor', 'target', 'bin', 'obj']);
  const walk = (d) => {
    for (const entry of readdirSync(d, { withFileTypes: true })) {
      if (entry.name.startsWith('.') && entry.name !== '.') continue;
      const p = join(d, entry.name);
      if (entry.isDirectory()) {
        if (!skip.has(entry.name)) walk(p);
        continue;
      }
      if (!exts.has(extname(entry.name))) continue;
      const text = readFileSync(p, 'utf8');
      text.split('\n').forEach((line, i) => {
        for (const m of line.matchAll(RE_REF)) {
          if (!refs.has(m[1])) refs.set(m[1], `${relative(root, p)}:${i + 1}`);
        }
      });
    }
  };
  if (existsSync(dir)) walk(dir);
  for (const [id, place] of refs) {
    if (!defs.has(id)) fail('E3', `源码引用了不存在的编号 ${id}（${place}）`);
  }
}

// ---------- W1 追踪矩阵覆盖 ----------
const matrixDoc = [...docs.entries()].find(([n]) => n.startsWith('11-'));
const covered = (id) => {
  if (!matrixDoc) return true;
  const text = matrixDoc[1];
  if (text.includes(id)) return true;
  const m = id.match(RE_ID);
  if (!m) return false;
  const [, prefix, digits] = m;
  const n = num(digits);
  for (const r of text.matchAll(RE_RANGE)) {
    if (r[1] !== prefix) continue;
    const lo = Math.min(num(r[2]), num(r[3]));
    const hi = Math.max(num(r[2]), num(r[3]));
    if (n >= lo && n <= hi) return true;
  }
  for (const r of text.matchAll(RE_COMPOUND)) {
    if (r[1] !== prefix) continue;
    for (const part of r[2].match(/\d{3}/g) ?? []) if (num(part) === n) return true;
  }
  return false;
};

let uncovered = 0;
let unreferenced = 0;
const samples = [];
for (const id of [...defs.keys()].sort()) {
  if (!covered(id)) {
    uncovered++;
    warn('W1', `追踪矩阵未覆盖 ${id}`);
  }
  if (codeRoot && !refs.has(id)) {
    unreferenced++;
    if (samples.length < 8) samples.push(id);
  }
}

// ---------- 输出 ----------
const fmt = (n) => String(n).padStart(3, ' ');
console.log('');
console.log(`规格守卫 · ${root}`);
console.log(`分册 ${fmt(docs.size)} 份 · 需求 ${fmt(defs.size)} 条 · 矩阵覆盖 ${fmt(defs.size - uncovered)}/${defs.size}` +
  (codeRoot ? ` · 源码引用 ${refs.size} 条` : ' · 源码引用未检查（加 --code <目录>）'));
console.log('');

if (errors.length) {
  console.log(`错误 ${errors.length} 项：`);
  [...new Set(errors)].sort().forEach((e) => console.log(`  ✗ ${e}`));
  console.log('');
}
if (warns.length) {
  console.log(`警告 ${warns.length} 项：`);
  [...new Set(warns)].sort().forEach((w) => console.log(`  ! ${w}`));
  console.log('');
}
if (unreferenced > 0) {
  console.log(`提示 尚未被源码引用的需求 ${unreferenced}/${defs.size} 条（示例：${samples.join('、')}…）`);
  console.log('');
}

if (!errors.length && (!strict || !warns.length)) {
  console.log('通过');
  process.exit(0);
}
console.log('未通过：改文档或改代码，不要加白名单。');
process.exit(1);
