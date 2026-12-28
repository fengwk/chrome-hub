import * as crypto from 'node:crypto';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { spawnSync } from 'node:child_process';
import { extractFileFromTarGz, isTarGzFile } from './archive.mjs';

export const DEFAULT_REPO = 'fengwk/chrome-hub';
export const BINARY_BASENAME = 'chrome-hub-cli';
export const METADATA_FILENAME = 'install-meta.json';
const LOCK_STALE_MS = 5 * 60 * 1000;
const LOCK_WAIT_TIMEOUT_MS = 120 * 1000;
const DOWNLOAD_TIMEOUT_MS = 120 * 1000;

export function resolveTargetAsset(platform = process.platform, arch = process.arch) {
  const osMap = {
    linux: 'linux',
    darwin: 'darwin',
    win32: 'windows',
  };
  const archMap = {
    x64: 'amd64',
    arm64: 'arm64',
  };
  const goos = osMap[platform];
  const goarch = archMap[arch];
  if (!goos || !goarch) {
    throw new Error(`Unsupported platform/arch for ${BINARY_BASENAME}: ${platform}/${arch}`);
  }
  const binName = platform === 'win32' ? `${BINARY_BASENAME}.exe` : BINARY_BASENAME;
  return {
    platform,
    arch,
    goos,
    goarch,
    binName,
    assetName: `${BINARY_BASENAME}-${goos}-${goarch}.tar.gz`,
  };
}

export function resolveCacheDir(env = process.env) {
  const override = (env.CHROME_HUB_BIN_DIR || '').trim();
  if (override) {
    return path.resolve(override);
  }
  const home = env.HOME || env.USERPROFILE || os.homedir();
  return path.join(home, '.chrome-hub', 'bin');
}

export function resolveCachedBinaryPath(env = process.env, platform = process.platform, arch = process.arch) {
  const target = resolveTargetAsset(platform, arch);
  return path.join(resolveCacheDir(env), target.binName);
}

export function readInstallMetadata(cacheDir) {
  const metaPath = path.join(cacheDir, METADATA_FILENAME);
  if (!fs.existsSync(metaPath)) return null;
  try {
    return JSON.parse(fs.readFileSync(metaPath, 'utf8'));
  } catch {
    return null;
  }
}

export function applyDownloadMirror(rawUrl, env = process.env) {
  const mirror = (env.CHROME_HUB_GITHUB_MIRROR || env.GITHUB_MIRROR || '').trim();
  if (!mirror) return rawUrl;
  const normalizedMirror = mirror.endsWith('/') ? mirror : `${mirror}/`;
  if (rawUrl.startsWith('https://github.com/')) {
    return `${normalizedMirror}${rawUrl}`;
  }
  return rawUrl;
}

export function sha256Hex(buffer) {
  return crypto.createHash('sha256').update(buffer).digest('hex');
}

export function parseExpectedSha256(text, assetName) {
  const lines = String(text || '').split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  for (const line of lines) {
    const namedMatch = line.match(/^([0-9a-fA-F]{64})\s+\*?(.+)$/);
    if (namedMatch) {
      const filePart = path.posix.basename(namedMatch[2].trim().replace(/\\/g, '/'));
      if (filePart === assetName) {
        return namedMatch[1].toLowerCase();
      }
      continue;
    }
    const bareMatch = line.match(/^([0-9a-fA-F]{64})$/);
    if (bareMatch && lines.length === 1) {
      return bareMatch[1].toLowerCase();
    }
  }
  throw new Error(`Checksum for "${assetName}" not found in checksum manifest`);
}

function buildHeaders(env, accept = 'application/vnd.github+json') {
  const headers = {
    'User-Agent': 'chrome-hub-skill-wrapper',
  };
  if (accept) headers.Accept = accept;
  const token = (env.GITHUB_TOKEN || env.GH_TOKEN || '').trim();
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  return headers;
}

async function fetchWithTimeout(url, init = {}, timeoutMs = DOWNLOAD_TIMEOUT_MS, fetchImpl = globalThis.fetch) {
  if (typeof fetchImpl !== 'function') {
    throw new Error('Node.js >= 18 with built-in fetch is required to download chrome-hub-cli');
  }
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetchImpl(url, { ...init, signal: controller.signal });
  } catch (err) {
    if (err && err.name === 'AbortError') {
      throw new Error(`Timed out after ${Math.round(timeoutMs / 1000)}s requesting ${url}`);
    }
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

export async function resolveReleaseDownload({ target, env = process.env, versionTag = '', fetchImpl = globalThis.fetch }) {
  const pinnedTag = (versionTag || env.CHROME_HUB_VERSION || '').trim();
  const baseOverride = (env.CHROME_HUB_DOWNLOAD_BASE_URL || '').trim().replace(/\/+$/, '');

  if (baseOverride && pinnedTag) {
    return {
      tag: pinnedTag,
      assetUrl: `${baseOverride}/${pinnedTag}/${target.assetName}`,
      checksumUrl: `${baseOverride}/${pinnedTag}/${target.assetName}.sha256`,
      fallbackChecksumUrl: `${baseOverride}/${pinnedTag}/SHA256SUMS`,
    };
  }

  const repo = (env.CHROME_HUB_REPO || DEFAULT_REPO).trim();
  const apiBase = (env.CHROME_HUB_RELEASE_API_URL || `https://api.github.com/repos/${repo}/releases`).trim().replace(/\/+$/, '');
  const apiUrl = pinnedTag ? `${apiBase}/tags/${encodeURIComponent(pinnedTag)}` : `${apiBase}?per_page=10`;

  const resp = await fetchWithTimeout(apiUrl, { headers: buildHeaders(env) }, 30_000, fetchImpl);
  if (!resp.ok) {
    throw new Error(`GitHub Release query failed (HTTP ${resp.status}) at ${apiUrl}`);
  }
  const payload = await resp.json();
  const releases = Array.isArray(payload) ? payload : [payload];

  const candidate = releases.find((rel) => {
    if (!rel || rel.draft || !Array.isArray(rel.assets)) return false;
    return rel.assets.some((asset) => asset?.name === target.assetName);
  });

  if (!candidate) {
    const scope = pinnedTag ? `tag ${pinnedTag}` : `latest releases of ${repo}`;
    throw new Error(`No prebuilt asset "${target.assetName}" found in ${scope}`);
  }

  const tag = candidate.tag_name;
  const asset = candidate.assets.find((item) => item.name === target.assetName);
  const directSha = candidate.assets.find((item) => item.name === `${target.assetName}.sha256`);
  const sumsAsset = candidate.assets.find((item) => item.name === 'SHA256SUMS');

  const assetUrl = baseOverride
    ? `${baseOverride}/${tag}/${target.assetName}`
    : applyDownloadMirror(asset.browser_download_url, env);
  const checksumUrl = baseOverride
    ? `${baseOverride}/${tag}/${target.assetName}.sha256`
    : directSha
      ? applyDownloadMirror(directSha.browser_download_url, env)
      : sumsAsset
        ? applyDownloadMirror(sumsAsset.browser_download_url, env)
        : null;
  const fallbackChecksumUrl = !directSha || !sumsAsset
    ? null
    : baseOverride
      ? `${baseOverride}/${tag}/SHA256SUMS`
      : applyDownloadMirror(sumsAsset.browser_download_url, env);

  if (!checksumUrl) {
    throw new Error(`Release ${tag} is missing SHA-256 checksum asset for ${target.assetName}`);
  }

  return { tag, assetUrl, checksumUrl, fallbackChecksumUrl };
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function withInstallLock(cacheDir, fn) {
  fs.mkdirSync(cacheDir, { recursive: true });
  const lockDir = path.join(cacheDir, '.install.lock');
  const deadline = Date.now() + LOCK_WAIT_TIMEOUT_MS;

  while (true) {
    try {
      fs.mkdirSync(lockDir);
      break;
    } catch (err) {
      if (err?.code !== 'EEXIST') throw err;
      try {
        const stat = fs.statSync(lockDir);
        if (Date.now() - stat.mtimeMs > LOCK_STALE_MS) {
          fs.rmSync(lockDir, { recursive: true, force: true });
          continue;
        }
      } catch {
        continue;
      }
      if (Date.now() > deadline) {
        throw new Error(`Timed out waiting for install lock at ${lockDir}`);
      }
      await sleep(100);
    }
  }

  try {
    return await fn();
  } finally {
    fs.rmSync(lockDir, { recursive: true, force: true });
  }
}

function writeBinaryAtomically(binaryBuffer, destPath, platform) {
  const dir = path.dirname(destPath);
  fs.mkdirSync(dir, { recursive: true });
  const tmpPath = path.join(dir, `.${path.basename(destPath)}.tmp-${process.pid}-${crypto.randomBytes(4).toString('hex')}`);
  try {
    fs.writeFileSync(tmpPath, binaryBuffer, { mode: platform === 'win32' ? 0o666 : 0o755 });
    if (platform !== 'win32') {
      fs.chmodSync(tmpPath, 0o755);
    }
    if (platform === 'darwin') {
      // Remove quarantine attribute if present so unsigned downloaded binaries can execute cleanly.
      spawnSync('xattr', ['-d', 'com.apple.quarantine', tmpPath], { stdio: 'ignore' });
    }
    if (platform === 'win32' && fs.existsSync(destPath)) {
      fs.rmSync(destPath, { force: true });
    }
    fs.renameSync(tmpPath, destPath);
  } catch (err) {
    fs.rmSync(tmpPath, { force: true });
    throw err;
  }
}

function writeMetadata(cacheDir, meta) {
  const metaPath = path.join(cacheDir, METADATA_FILENAME);
  const tmpPath = `${metaPath}.tmp-${process.pid}`;
  fs.writeFileSync(tmpPath, `${JSON.stringify(meta, null, 2)}\n`, 'utf8');
  fs.renameSync(tmpPath, metaPath);
}

async function downloadText(url, env, fetchImpl) {
  const resp = await fetchWithTimeout(url, { headers: buildHeaders(env, null) }, 30_000, fetchImpl);
  if (!resp.ok) {
    throw new Error(`Download failed (HTTP ${resp.status}) at ${url}`);
  }
  return await resp.text();
}

async function downloadBuffer(url, env, fetchImpl) {
  const resp = await fetchWithTimeout(url, { headers: buildHeaders(env, null) }, DOWNLOAD_TIMEOUT_MS, fetchImpl);
  if (!resp.ok) {
    throw new Error(`Download failed (HTTP ${resp.status}) at ${url}`);
  }
  return Buffer.from(await resp.arrayBuffer());
}

export async function installFromRelease({
  env = process.env,
  platform = process.platform,
  arch = process.arch,
  versionTag = '',
  force = false,
  log = (msg) => process.stderr.write(`${msg}\n`),
  fetchImpl = globalThis.fetch,
} = {}) {
  const target = resolveTargetAsset(platform, arch);
  const cacheDir = resolveCacheDir(env);
  const destPath = path.join(cacheDir, target.binName);

  return await withInstallLock(cacheDir, async () => {
    if (!force && fs.existsSync(destPath)) {
      return { binPath: destPath, source: 'cache', tag: readInstallMetadata(cacheDir)?.tag || null };
    }

    const release = await resolveReleaseDownload({ target, env, versionTag, fetchImpl });
    log(`[chrome-hub-skill] Downloading ${BINARY_BASENAME} ${release.tag} (${target.goos}/${target.goarch})...`);

    const archiveBuf = await downloadBuffer(release.assetUrl, env, fetchImpl);
    let checksumText;
    try {
      checksumText = await downloadText(release.checksumUrl, env, fetchImpl);
    } catch (err) {
      if (!release.fallbackChecksumUrl) throw err;
      checksumText = await downloadText(release.fallbackChecksumUrl, env, fetchImpl);
    }

    const expectedHash = parseExpectedSha256(checksumText, target.assetName);
    const actualHash = sha256Hex(archiveBuf);
    if (actualHash !== expectedHash) {
      throw new Error(
        `SHA-256 verification failed for ${target.assetName}: expected ${expectedHash}, got ${actualHash}`,
      );
    }

    const binaryBuf = extractFileFromTarGz(archiveBuf, target.binName);
    writeBinaryAtomically(binaryBuf, destPath, platform);
    writeMetadata(cacheDir, {
      tag: release.tag,
      assetName: target.assetName,
      sha256: actualHash,
      installedAt: new Date().toISOString(),
    });
    log(`[chrome-hub-skill] Installed ${BINARY_BASENAME} ${release.tag} to ${destPath}`);
    return { binPath: destPath, source: 'downloaded', tag: release.tag };
  });
}

export async function installFromLocal({
  localPath,
  env = process.env,
  platform = process.platform,
  arch = process.arch,
  log = (msg) => process.stderr.write(`${msg}\n`),
} = {}) {
  const resolved = path.resolve(localPath);
  if (!fs.existsSync(resolved) || !fs.statSync(resolved).isFile()) {
    throw new Error(`Local install source not found: ${resolved}`);
  }
  const target = resolveTargetAsset(platform, arch);
  const cacheDir = resolveCacheDir(env);
  const destPath = path.join(cacheDir, target.binName);

  return await withInstallLock(cacheDir, async () => {
    const raw = fs.readFileSync(resolved);
    const binaryBuf = isTarGzFile(resolved) ? extractFileFromTarGz(raw, target.binName) : raw;
    writeBinaryAtomically(binaryBuf, destPath, platform);
    writeMetadata(cacheDir, {
      tag: 'local',
      assetName: path.basename(resolved),
      sha256: sha256Hex(raw),
      installedAt: new Date().toISOString(),
    });
    log(`[chrome-hub-skill] Installed local ${BINARY_BASENAME} to ${destPath}`);
    return { binPath: destPath, source: 'local', tag: 'local' };
  });
}
