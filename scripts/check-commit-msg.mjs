#!/usr/bin/env node
// 提交信息守卫（MH-SPEC-17 FR-GIT-001 ~ FR-GIT-005）。
//
// 用法：
//   node scripts/check-commit-msg.mjs <message-file>     # commit-msg hook
//   node scripts/check-commit-msg.mjs --message "feat(ui): 中文摘要"
//   node scripts/check-commit-msg.mjs --range HEAD~3..HEAD
//
// 规则见 docs/17-工程规范-版本控制与提交信息.md：
//   - 人工提交必须是中文 Conventional Commits；
//   - 自动生成 Merge/Revert/fixup!/squash!/amend! 消息跳过；
//   - 标题 <= 72 列（中文按 2 列），摘要 <= 50 列，标题后空行，正文中文。

import { readFileSync, existsSync } from 'node:fs';
import { execFileSync } from 'node:child_process';

const TYPES = new Set([
  'feat',
  'fix',
  'docs',
  'style',
  'refactor',
  'perf',
  'test',
  'build',
  'ci',
  'chore',
  'revert',
]);

// type(scope)!: 中文摘要
const HEADER_RE =
  /^(feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert)(?:\(([a-z0-9][a-z0-9._/-]*)\))?(!)?: (.+)$/;
const HAN_RE = /\p{Script=Han}/u;
const AUTO_RE = /^(?:Merge\b|Revert\s+"|fixup!|squash!|amend!)/;

function isWide(cp) {
  return (
    (cp >= 0x1100 && cp <= 0x115f) ||
    (cp >= 0x2e80 && cp <= 0xa4cf) ||
    (cp >= 0xac00 && cp <= 0xd7a3) ||
    (cp >= 0xf900 && cp <= 0xfaff) ||
    (cp >= 0xfe10 && cp <= 0xfe19) ||
    (cp >= 0xfe30 && cp <= 0xfe6f) ||
    (cp >= 0xff00 && cp <= 0xff60) ||
    (cp >= 0xffe0 && cp <= 0xffe6) ||
    (cp >= 0x1f300 && cp <= 0x1faff) ||
    (cp >= 0x20000 && cp <= 0x3fffd)
  );
}

function displayWidth(text) {
  let width = 0;
  for (const ch of text) width += isWide(ch.codePointAt(0)) ? 2 : 1;
  return width;
}

function stripComments(raw) {
  const lines = raw.replace(/\r\n?/g, '\n').split('\n');
  const kept = [];
  for (const line of lines) {
    if (line.startsWith('# ------------------------ >8')) break;
    if (line.startsWith('#')) continue;
    kept.push(line);
  }
  while (kept.length > 0 && kept[kept.length - 1].trim() === '') kept.pop();
  return kept.join('\n').trim();
}

function validate(raw, label) {
  const text = stripComments(raw);
  if (!text) return [`${label}: 提交信息为空`];

  const lines = text.split('\n');
  const header = lines[0];
  if (AUTO_RE.test(header.trim())) return [];

  const errors = [];
  if (!HAN_RE.test(header)) {
    errors.push(`${label}:1 标题必须包含中文`);
  }

  const match = header.match(HEADER_RE);
  if (!match) {
    errors.push(`${label}:1 标题必须符合 \`type(scope)!: 中文摘要\`（type 见 MH-SPEC-17 FR-GIT-002）`);
  } else {
    const [, , , breaking, subject] = match;
    if (HAN_RE.test(header) && !HAN_RE.test(subject)) {
      errors.push(`${label}:1 标题摘要必须包含中文`);
    }
    if (/[。.]\s*$/.test(subject)) {
      errors.push(`${label}:1 标题不得以句号结尾`);
    }
    if (subject !== subject.trim()) {
      errors.push(`${label}:1 标题摘要结尾不得有空格`);
    }
    if (displayWidth(subject) > 50) {
      errors.push(`${label}:1 标题摘要不得超过 50 列（当前 ${displayWidth(subject)} 列）`);
    }
    if (displayWidth(header) > 72) {
      errors.push(`${label}:1 标题整行不得超过 72 列（当前 ${displayWidth(header)} 列）`);
    }
    if (breaking && !/^BREAKING[ -]CHANGE:/m.test(text)) {
      errors.push(`${label}:1 带 \`!\` 的提交必须在正文写 \`BREAKING CHANGE:\``);
    }
  }

  if (lines.length > 1) {
    if (lines[1].trim() !== '') {
      errors.push(`${label}:2 标题与正文之间必须空一行`);
    }
    // 页脚/签名字段允许英文；正文（prose）必须中文。
    const footerRe =
      /^(?:BREAKING[ -]CHANGE|Refs|Closes|Fixes|Resolves|Signed-off-by|Co-authored-by|Reviewed-by|See also):/i;
    const body = lines
      .slice(1)
      .filter((line) => !footerRe.test(line.trim()))
      .join('\n')
      .trim();
    if (body && !HAN_RE.test(body)) {
      errors.push(`${label}:3 正文必须使用中文（技术标识、路径、URL 可保留英文）`);
    }
  }

  const breakingIdx = lines.findIndex((line) => /^BREAKING[ -]CHANGE:/i.test(line.trim()));
  if (breakingIdx >= 0 && !HAN_RE.test(lines[breakingIdx])) {
    errors.push(`${label}:${breakingIdx + 1} \`BREAKING CHANGE:\` 说明必须使用中文`);
  }

  return errors;
}

function checkRange(range) {
  const [from, to] = range.split('..');
  if (to !== undefined && /^0{40}$/.test(to)) {
    console.log('✓ 提交信息通过（0 条提交：无新提交）');
    return;
  }
  let spec = range;
  if (to !== undefined && /^0{40}$/.test(from)) {
    spec = to;
  }

  let output;
  try {
    output = execFileSync(
      'git',
      ['log', '--no-merges', '--format=%H%x00%B%x00', spec],
      { encoding: 'utf8', maxBuffer: 100 * 1024 * 1024 },
    );
  } catch (error) {
    console.error(`✗ 无法读取提交范围 ${range}：${error.message}`);
    process.exit(2);
  }

  const parts = output.split('\u0000');
  const commits = [];
  for (let i = 0; i + 1 < parts.length; i += 2) {
    const hash = parts[i].trim();
    if (!hash) continue;
    commits.push({ hash, message: parts[i + 1] });
  }

  const errors = [];
  for (const { hash, message } of commits) {
    const label = hash.slice(0, 8);
    errors.push(...validate(message, label));
  }

  if (errors.length > 0) {
    console.error(`✗ 提交信息校验失败（${commits.length} 条提交，${errors.length} 个问题）：`);
    for (const error of errors) console.error(`  - ${error}`);
    console.error('');
    console.error('规则：docs/17-工程规范-版本控制与提交信息.md');
    process.exit(1);
  }

  console.log(`✓ 提交信息通过（${commits.length} 条提交）`);
}

function parseArgs(argv) {
  const args = argv.slice(2);
  if (args.includes('--help') || args.includes('-h')) {
    console.log('用法：node scripts/check-commit-msg.mjs <message-file> | --message <text> | --range <rev-range>');
    process.exit(0);
  }

  const rangeIdx = args.indexOf('--range');
  if (rangeIdx >= 0) {
    const range = args[rangeIdx + 1];
    if (!range) {
      console.error('✗ --range 需要提交范围，例如 HEAD~3..HEAD');
      process.exit(2);
    }
    return { range };
  }

  const messageIdx = args.indexOf('--message');
  if (messageIdx >= 0) {
    const message = args[messageIdx + 1];
    if (message === undefined) {
      console.error('✗ --message 需要提交信息文本');
      process.exit(2);
    }
    return { message };
  }

  const file = args[0];
  if (!file) {
    console.error('用法：node scripts/check-commit-msg.mjs <message-file> | --message <text> | --range <rev-range>');
    process.exit(2);
  }
  return { file };
}

const { file, message, range } = parseArgs(process.argv);

if (range) {
  checkRange(range);
} else if (message !== undefined) {
  const errors = validate(message, '<message>');
  if (errors.length > 0) {
    console.error('✗ 提交信息校验失败：');
    for (const error of errors) console.error(`  - ${error}`);
    console.error('');
    console.error('规则：docs/17-工程规范-版本控制与提交信息.md');
    process.exit(1);
  }
  console.log('✓ 提交信息通过');
} else {
  if (!existsSync(file)) {
    console.error(`✗ 找不到提交信息文件：${file}`);
    process.exit(2);
  }
  const errors = validate(readFileSync(file, 'utf8'), file);
  if (errors.length > 0) {
    console.error('✗ 提交信息校验失败：');
    for (const error of errors) console.error(`  - ${error}`);
    console.error('');
    console.error('规则：docs/17-工程规范-版本控制与提交信息.md');
    process.exit(1);
  }
  console.log('✓ 提交信息通过');
}
