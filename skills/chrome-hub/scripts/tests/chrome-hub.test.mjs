import assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as http from 'node:http';
import * as os from 'node:os';
import * as path from 'node:path';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { createSingleFileTarGz, extractFileFromTarGz } from '../src/archive.mjs';
import { httpGet, resolveProxyUrl, shouldBypassProxy } from '../src/http.mjs';
import {
  applyDownloadMirror,
  installFromLocal,
  installFromRelease,
  parseExpectedSha256,
  resolveTargetAsset,
  sha256Hex,
} from '../src/installer.mjs';
import { detectSetupHint, inspectBinaryStatus } from '../src/runtime.mjs';

const TEST_DIR = path.dirname(fileURLToPath(import.meta.url));
const SKILL_DIR = path.resolve(TEST_DIR, '..', '..');
const WRAPPER_SCRIPT = path.join(SKILL_DIR, 'scripts', 'chrome-hub.mjs');

function makeTempDir(prefix = 'chrome-hub-skill-test-') {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix));
}

function writeFakeCliScript(filePath, body) {
  fs.writeFileSync(filePath, `#!/usr/bin/env node\n${body}\n`, { mode: 0o755 });
  fs.chmodSync(filePath, 0o755);
}

function runNode(args, env) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, args, { env, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (chunk) => { stdout += chunk.toString('utf8'); });
    child.stderr.on('data', (chunk) => { stderr += chunk.toString('utf8'); });
    child.on('error', reject);
    child.on('close', (status) => resolve({ status, stdout, stderr }));
  });
}

test('wrapper preserves large JSON, stderr and exit status through slow pipes', async () => {
  async function readSlowly(stream) {
    const chunks = [];
    for await (const chunk of stream) {
      chunks.push(chunk);
      await delay(5);
    }
    return Buffer.concat(chunks);
  }

  const tmp = makeTempDir();
  try {
    const env = { HOME: tmp, CHROME_HUB_BIN: process.execPath };
    const expectedOut = Buffer.from(JSON.stringify({ text: '页面'.repeat(600000) }));
    const expectedErr = Buffer.from('diagnostic'.repeat(110000));
    for (const code of [0, 23]) {
      const child = spawn(process.execPath, [WRAPPER_SCRIPT, '-e', `
        process.stdout.write(JSON.stringify({ text: '页面'.repeat(600000) }));
        process.stderr.write('diagnostic'.repeat(110000));
        process.exitCode = ${code};
      `], { env, stdio: ['ignore', 'pipe', 'pipe'] });
      const [[status], stdout, stderr] = await Promise.all([
        once(child, 'close'), readSlowly(child.stdout), readSlowly(child.stderr),
      ]);
      assert.equal(status, code);
      assert.deepEqual([stdout.length, stderr.length], [expectedOut.length, expectedErr.length]);
      assert.ok(stdout.equals(expectedOut));
      assert.ok(stderr.equals(expectedErr));
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('resolveTargetAsset maps Linux, macOS, and Windows targets', () => {
  assert.deepEqual(resolveTargetAsset('linux', 'x64'), {
    platform: 'linux',
    arch: 'x64',
    goos: 'linux',
    goarch: 'amd64',
    binName: 'chrome-hub-cli',
    assetName: 'chrome-hub-cli-linux-amd64.tar.gz',
  });
  assert.equal(resolveTargetAsset('darwin', 'arm64').assetName, 'chrome-hub-cli-darwin-arm64.tar.gz');
  assert.equal(resolveTargetAsset('win32', 'x64').assetName, 'chrome-hub-cli-windows-amd64.tar.gz');
  assert.equal(resolveTargetAsset('win32', 'x64').binName, 'chrome-hub-cli.exe');
  assert.throws(() => resolveTargetAsset('freebsd', 'x64'), /Unsupported platform/);
});

test('extractFileFromTarGz round-trips binary content and rejects missing file', () => {
  const payload = Buffer.from('#!/bin/sh\necho ok\n', 'utf8');
  const archive = createSingleFileTarGz('chrome-hub-cli', payload);
  const extracted = extractFileFromTarGz(archive, 'chrome-hub-cli');
  assert.deepEqual(extracted, payload);
  assert.throws(() => extractFileFromTarGz(archive, 'other-bin'), /did not contain expected binary/);
});

test('parseExpectedSha256 supports per-file sha256 and SHA256SUMS manifests', () => {
  const hash = 'a'.repeat(64);
  assert.equal(parseExpectedSha256(`${hash}\n`, 'chrome-hub-cli-linux-amd64.tar.gz'), hash);
  assert.equal(
    parseExpectedSha256(
      `${'b'.repeat(64)}  chrome-hub-cli-darwin-arm64.tar.gz\n${hash}  chrome-hub-cli-linux-amd64.tar.gz\n`,
      'chrome-hub-cli-linux-amd64.tar.gz',
    ),
    hash,
  );
  assert.throws(() => parseExpectedSha256(`${'c'.repeat(64)}  other.tar.gz`, 'missing.tar.gz'), /not found/);
});

test('applyDownloadMirror rewrites GitHub download URLs only when mirror is set', () => {
  const raw = 'https://github.com/fengwk/chrome-hub/releases/download/v0.1.0/chrome-hub-cli-linux-amd64.tar.gz';
  assert.equal(applyDownloadMirror(raw, {}), raw);
  assert.equal(
    applyDownloadMirror(raw, { CHROME_HUB_GITHUB_MIRROR: 'https://mirror.example.com' }),
    `https://mirror.example.com/${raw}`,
  );
});

test('auto-downloads from mock GitHub release, verifies SHA-256, caches, and passes through args', async () => {
  const tmp = makeTempDir();
  const binDir = path.join(tmp, 'cache-bin');
  const target = resolveTargetAsset(process.platform, process.arch);

  const fakeCliSource = Buffer.from(
    `#!/usr/bin/env node\nconsole.log(JSON.stringify({ ok: true, argv: process.argv.slice(2) }));\n`,
    'utf8',
  );
  const archiveBuf = createSingleFileTarGz(target.binName, fakeCliSource);
  const archiveHash = sha256Hex(archiveBuf);

  let downloadCount = 0;
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://127.0.0.1');
    if (url.pathname === '/releases') {
      const origin = `http://127.0.0.1:${server.address().port}`;
      res.setHeader('content-type', 'application/json');
      res.end(JSON.stringify([
        {
          tag_name: 'v0.1.0-alpha.1',
          draft: false,
          prerelease: true,
          assets: [
            { name: target.assetName, browser_download_url: `${origin}/dl/${target.assetName}` },
            { name: `${target.assetName}.sha256`, browser_download_url: `${origin}/dl/${target.assetName}.sha256` },
          ],
        },
      ]));
      return;
    }
    if (url.pathname === `/dl/${target.assetName}`) {
      downloadCount++;
      res.end(archiveBuf);
      return;
    }
    if (url.pathname === `/dl/${target.assetName}.sha256`) {
      res.end(`${archiveHash}  ${target.assetName}\n`);
      return;
    }
    res.statusCode = 404;
    res.end('not found');
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;

  try {
    const testEnv = {
      ...process.env,
      CHROME_HUB_BIN: '',
      CHROME_HUB_BIN_DIR: binDir,
      CHROME_HUB_IGNORE_PATH: '1',
      CHROME_HUB_RELEASE_API_URL: `${origin}/releases`,
    };

    // First call triggers download and runs passthrough command cleanly without polluting stdout.
    const first = await runNode([WRAPPER_SCRIPT, 'browsers', '--json'], testEnv);
    assert.equal(first.status, 0, first.stderr);
    assert.deepEqual(JSON.parse(first.stdout), { ok: true, argv: ['browsers', '--json'] });
    assert.match(first.stderr, /Downloading chrome-hub-cli v0\.1\.0-alpha\.1/);
    assert.equal(downloadCount, 1);

    // Second call uses cache directly without re-downloading.
    const second = await runNode([WRAPPER_SCRIPT, 'status', '--json'], testEnv);
    assert.equal(second.status, 0, second.stderr);
    assert.deepEqual(JSON.parse(second.stdout), { ok: true, argv: ['status', '--json'] });
    assert.equal(second.stderr, '');
    assert.equal(downloadCount, 1);

    // --wrapper-status reports cached binary and metadata.
    const statusRes = await runNode([WRAPPER_SCRIPT, '--wrapper-status'], testEnv);
    assert.equal(statusRes.status, 0, statusRes.stderr);
    const statusJson = JSON.parse(statusRes.stdout);
    assert.equal(statusJson.ready, true);
    assert.equal(statusJson.source, 'cache');
    assert.equal(statusJson.meta.tag, 'v0.1.0-alpha.1');
  } finally {
    server.closeAllConnections?.();
    server.close();
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('installFromRelease rejects corrupted SHA-256 checksums without installing', async () => {
  const tmp = makeTempDir();
  const binDir = path.join(tmp, 'cache-bin');
  const target = resolveTargetAsset(process.platform, process.arch);
  const archiveBuf = createSingleFileTarGz(target.binName, Buffer.from('corrupt'));

  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://127.0.0.1');
    const origin = `http://127.0.0.1:${server.address().port}`;
    if (url.pathname === '/releases') {
      res.setHeader('content-type', 'application/json');
      res.end(JSON.stringify([
        {
          tag_name: 'v0.1.0-alpha.1',
          draft: false,
          assets: [
            { name: target.assetName, browser_download_url: `${origin}/dl/${target.assetName}` },
            { name: `${target.assetName}.sha256`, browser_download_url: `${origin}/dl/${target.assetName}.sha256` },
          ],
        },
      ]));
      return;
    }
    if (url.pathname === `/dl/${target.assetName}`) {
      res.end(archiveBuf);
      return;
    }
    if (url.pathname === `/dl/${target.assetName}.sha256`) {
      res.end(`${'0'.repeat(64)}  ${target.assetName}\n`);
      return;
    }
    res.statusCode = 404;
    res.end();
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;

  try {
    await assert.rejects(
      () => installFromRelease({
        env: { CHROME_HUB_BIN_DIR: binDir, CHROME_HUB_RELEASE_API_URL: `${origin}/releases` },
        log: () => {},
      }),
      /SHA-256 verification failed/,
    );
    assert.equal(fs.existsSync(path.join(binDir, target.binName)), false);
  } finally {
    server.closeAllConnections?.();
    server.close();
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('installFromLocal installs from .tar.gz archive and wrapper emits setup hint on missing config', async () => {
  const tmp = makeTempDir();
  const binDir = path.join(tmp, 'cache-bin');
  const target = resolveTargetAsset(process.platform, process.arch);

  const fakeMissingCfgCli = Buffer.from(
    `#!/usr/bin/env node
process.stdout.write(JSON.stringify({ success: false, error: { code: "invalid_request", message: "CHROME_HUB_URL is not configured (set env or ~/.chrome-hub/config.json)" } }) + "\\n");
process.exit(2);
`,
    'utf8',
  );
  const archivePath = path.join(tmp, target.assetName);
  fs.writeFileSync(archivePath, createSingleFileTarGz(target.binName, fakeMissingCfgCli));

  try {
    const installed = await installFromLocal({
      localPath: archivePath,
      env: { CHROME_HUB_BIN_DIR: binDir },
      log: () => {},
    });
    assert.equal(installed.source, 'local');

    const run = await runNode([WRAPPER_SCRIPT, 'status', '--json'], {
      ...process.env,
      CHROME_HUB_BIN: '',
      CHROME_HUB_BIN_DIR: binDir,
      CHROME_HUB_IGNORE_PATH: '1',
    });
    assert.equal(run.status, 2);
    // stdout remains strict JSON from CLI; hint goes to stderr only.
    const parsedStdout = JSON.parse(run.stdout);
    assert.equal(parsedStdout.success, false);
    assert.match(run.stderr, /Missing Chrome Hub connection configuration/);
    assert.match(run.stderr, /CHROME_HUB_URL and CHROME_HUB_KEY/);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('inspectBinaryStatus honors explicit CHROME_HUB_BIN override and wrapper help works', () => {
  const tmp = makeTempDir();
  const fakeBin = path.join(tmp, 'custom-cli');
  writeFakeCliScript(fakeBin, 'console.log("custom-ok");');

  try {
    const st = inspectBinaryStatus({ env: { CHROME_HUB_BIN: fakeBin } });
    assert.equal(st.ready, true);
    assert.equal(st.source, 'env');
    assert.equal(st.binPath, fakeBin);

    const help = execFileSync(process.execPath, [WRAPPER_SCRIPT, '--wrapper-help'], { encoding: 'utf8' });
    assert.match(help, /--wrapper-status/);
    assert.match(help, /CHROME_HUB_GITHUB_MIRROR/);

    assert.equal(detectSetupHint('normal error', WRAPPER_SCRIPT, SKILL_DIR), null);
    assert.match(
      detectSetupHint('CHROME_HUB_KEY is not configured', WRAPPER_SCRIPT, SKILL_DIR),
      /config\.json/,
    );
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('httpGet respects HTTP_PROXY / NO_PROXY and strips Authorization on cross-origin redirect', async () => {
  assert.equal(shouldBypassProxy('127.0.0.1', 'localhost,127.0.0.1,.internal'), true);
  assert.equal(shouldBypassProxy('192.168.1.50', '192.168.0.0/16'), true);
  assert.equal(shouldBypassProxy('api.github.com', 'localhost,127.0.0.1,.internal'), false);
  assert.equal(
    resolveProxyUrl(new URL('https://api.github.com'), { https_proxy: 'http://proxy.local:7890' })?.href,
    'http://proxy.local:7890/',
  );
  assert.equal(
    resolveProxyUrl(new URL('http://127.0.0.1:8080'), { http_proxy: 'http://proxy.local:7890', no_proxy: '127.0.0.1' }),
    null,
  );

  // Verify redirect follows to another origin without leaking Authorization header.
  let seenAuthOnTarget = null;
  const targetSrv = http.createServer((req, res) => {
    seenAuthOnTarget = req.headers.authorization || null;
    res.end('redirected-ok');
  });
  await new Promise((resolve) => targetSrv.listen(0, '127.0.0.1', resolve));

  const redirectSrv = http.createServer((req, res) => {
    res.statusCode = 302;
    res.setHeader('location', `http://127.0.0.1:${targetSrv.address().port}/asset`);
    res.end();
  });
  await new Promise((resolve) => redirectSrv.listen(0, '127.0.0.1', resolve));

  try {
    const res = await httpGet(`http://127.0.0.1:${redirectSrv.address().port}/start`, {
      headers: { Authorization: 'Bearer secret-token' },
      env: {},
    });
    assert.equal(res.status, 200);
    assert.equal(res.text(), 'redirected-ok');
    assert.equal(seenAuthOnTarget, null);
  } finally {
    redirectSrv.closeAllConnections?.();
    redirectSrv.close();
    targetSrv.closeAllConnections?.();
    targetSrv.close();
  }
});
