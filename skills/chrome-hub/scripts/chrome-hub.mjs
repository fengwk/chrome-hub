#!/usr/bin/env node
/**
 * Cross-platform wrapper for `chrome-hub-cli`:
 *   - Reuses CHROME_HUB_BIN, cached binary (~/.chrome-hub/bin), or PATH binary
 *   - On first run when missing, downloads the matching GitHub Release with SHA-256 verification
 *   - Transparently forwards all CLI arguments and emits contextual setup hints only on failure
 */

import * as fs from 'node:fs';
import * as path from 'node:path';
import { fileURLToPath } from 'node:url';
import { installFromLocal, installFromRelease } from './src/installer.mjs';
import { ensureBinary, inspectBinaryStatus, runPassthrough } from './src/runtime.mjs';

const SCRIPT_FILE = fs.realpathSync(fileURLToPath(import.meta.url));
const SKILL_DIR = path.resolve(path.dirname(SCRIPT_FILE), '..');

function printWrapperHelp() {
  process.stdout.write([
    'chrome-hub skill wrapper (cross-platform Node.js launcher)',
    '',
    'Usage:',
    `  node "${SCRIPT_FILE}" <chrome-hub-cli args...>`,
    `  node "${SCRIPT_FILE}" --wrapper-status`,
    `  node "${SCRIPT_FILE}" --wrapper-update [--version-tag <tag>] [--local <archive-or-bin>]`,
    `  node "${SCRIPT_FILE}" --wrapper-help`,
    '',
    'Environment overrides (optional):',
    '  CHROME_HUB_BIN                Use an explicit chrome-hub-cli executable',
    '  CHROME_HUB_BIN_DIR            Cache directory (default: ~/.chrome-hub/bin)',
    '  CHROME_HUB_VERSION            Pin a GitHub Release tag (e.g. v0.1.0-alpha.1)',
    '  CHROME_HUB_GITHUB_MIRROR      Mirror prefix for https://github.com/... downloads',
    '  CHROME_HUB_DOWNLOAD_BASE_URL  Custom mirror base URL (<base>/<tag>/<asset>)',
    '  GITHUB_TOKEN                  Optional token to raise GitHub API rate limits',
    '',
    `Full setup & troubleshooting: ${path.join(SKILL_DIR, 'scripts', 'README.md')}`,
  ].join('\n') + '\n');
}

function parseUpdateArgs(args) {
  let versionTag = '';
  let localPath = '';
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === '--version-tag' && args[i + 1]) {
      versionTag = args[++i];
    } else if (arg === '--local' && args[i + 1]) {
      localPath = args[++i];
    } else {
      throw new Error(`Unknown --wrapper-update argument: ${arg}`);
    }
  }
  return { versionTag, localPath };
}

async function main() {
  const argv = process.argv.slice(2);
  const first = argv[0];

  if (first === '--wrapper-help') {
    printWrapperHelp();
    return 0;
  }

  if (first === '--wrapper-status') {
    const status = inspectBinaryStatus();
    process.stdout.write(`${JSON.stringify(status, null, 2)}\n`);
    return 0;
  }

  if (first === '--wrapper-update') {
    const { versionTag, localPath } = parseUpdateArgs(argv.slice(1));
    const result = localPath
      ? await installFromLocal({ localPath })
      : await installFromRelease({ versionTag, force: true });
    process.stdout.write(`${JSON.stringify({ ok: true, ...result }, null, 2)}\n`);
    return 0;
  }

  const { binPath } = await ensureBinary();
  return await runPassthrough(binPath, argv, {
    env: process.env,
    scriptPath: SCRIPT_FILE,
    skillDir: SKILL_DIR,
  });
}

const isMain = process.argv[1] && (() => {
  try {
    return fs.realpathSync(process.argv[1]) === SCRIPT_FILE;
  } catch {
    return false;
  }
})();

if (isMain) {
  main().then(
    (code) => { process.exitCode = code; },
    (err) => {
      const msg = err instanceof Error ? err.message : String(err);
      const readmePath = path.join(SKILL_DIR, 'scripts', 'README.md');
      process.stderr.write([
        `[chrome-hub-skill] Error: ${msg}`,
        'If GitHub is unreachable, configure CHROME_HUB_GITHUB_MIRROR / CHROME_HUB_DOWNLOAD_BASE_URL,',
        `install a local archive with: node "${SCRIPT_FILE}" --wrapper-update --local <path>,`,
        'or point CHROME_HUB_BIN to a locally built chrome-hub-cli.',
        `Details: ${readmePath}`,
      ].join('\n') + '\n');
      process.exitCode = 1;
    },
  );
}
