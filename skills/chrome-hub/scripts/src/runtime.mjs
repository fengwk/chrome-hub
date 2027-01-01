import * as fs from 'node:fs';
import * as path from 'node:path';
import { spawn } from 'node:child_process';
import {
  installFromRelease,
  readInstallMetadata,
  resolveCacheDir,
  resolveCachedBinaryPath,
  resolveTargetAsset,
} from './installer.mjs';

const MAX_CAPTURE_BYTES = 16 * 1024;

export function isExecutableFile(filePath, platform = process.platform) {
  try {
    const stat = fs.statSync(filePath);
    if (!stat.isFile()) return false;
    if (platform !== 'win32') {
      fs.accessSync(filePath, fs.constants.X_OK);
    }
    return true;
  } catch {
    return false;
  }
}

export function findBinaryOnPath(binName, env = process.env, platform = process.platform) {
  const rawPath = env.PATH || env.Path || '';
  if (!rawPath) return null;
  const dirs = rawPath.split(path.delimiter).filter(Boolean);
  for (const dir of dirs) {
    const candidate = path.join(dir, binName);
    if (isExecutableFile(candidate, platform)) {
      return candidate;
    }
  }
  return null;
}

export function inspectBinaryStatus({
  env = process.env,
  platform = process.platform,
  arch = process.arch,
} = {}) {
  const target = resolveTargetAsset(platform, arch);
  const cacheDir = resolveCacheDir(env);
  const cachedPath = resolveCachedBinaryPath(env, platform, arch);
  const meta = readInstallMetadata(cacheDir);

  const envBin = (env.CHROME_HUB_BIN || '').trim();
  if (envBin) {
    return {
      ready: isExecutableFile(envBin, platform),
      source: 'env',
      binPath: envBin,
      cacheDir,
      target,
      meta,
    };
  }
  if (isExecutableFile(cachedPath, platform)) {
    return {
      ready: true,
      source: 'cache',
      binPath: cachedPath,
      cacheDir,
      target,
      meta,
    };
  }
  if (env.CHROME_HUB_IGNORE_PATH !== '1') {
    const pathBin = findBinaryOnPath(target.binName, env, platform);
    if (pathBin) {
      return {
        ready: true,
        source: 'path',
        binPath: pathBin,
        cacheDir,
        target,
        meta,
      };
    }
  }
  return {
    ready: false,
    source: 'missing',
    binPath: cachedPath,
    cacheDir,
    target,
    meta,
  };
}

export async function ensureBinary({
  env = process.env,
  platform = process.platform,
  arch = process.arch,
  log = (msg) => process.stderr.write(`${msg}\n`),
  httpClient,
} = {}) {
  const status = inspectBinaryStatus({ env, platform, arch });
  if (status.source === 'env') {
    if (!status.ready) {
      throw new Error(`CHROME_HUB_BIN points to a missing or non-executable file: ${status.binPath}`);
    }
    return { binPath: status.binPath, source: 'env' };
  }
  if (status.ready) {
    return { binPath: status.binPath, source: status.source };
  }
  return await installFromRelease({ env, platform, arch, log, ...(httpClient ? { httpClient } : {}) });
}

export function detectSetupHint(outputText, scriptPath, skillDir) {
  if (!/CHROME_HUB_(?:URL|KEY)\s+is\s+not\s+configured/i.test(outputText)) {
    return null;
  }
  const readmePath = path.join(skillDir, 'scripts', 'README.md');
  return [
    '[chrome-hub-skill] Missing Chrome Hub connection configuration.',
    'Ask the user for their Hub URL and API key (never echo secrets), then configure either:',
    '  - ~/.chrome-hub/config.json (chmod 600 on Unix): {"url":"https://<host>","key":"chk_..."}',
    '  - Or environment variables: CHROME_HUB_URL and CHROME_HUB_KEY',
    `Verify with: node "${scriptPath}" status --json`,
    `Details: ${readmePath}`,
  ].join('\n');
}

function appendTail(current, chunk) {
  const next = current + chunk.toString('utf8');
  if (next.length <= MAX_CAPTURE_BYTES) return next;
  return next.slice(next.length - MAX_CAPTURE_BYTES);
}

export function runPassthrough(binPath, args, {
  env = process.env,
  scriptPath = '',
  skillDir = '',
  stdout = process.stdout,
  stderr = process.stderr,
} = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(binPath, args, {
      env,
      stdio: ['inherit', 'pipe', 'pipe'],
      windowsHide: true,
    });

    let captured = '';

    // Honor backpressure and leave stderr open for the setup hint.
    for (const [input, output] of [[child.stdout, stdout], [child.stderr, stderr]]) {
      input.on('data', (chunk) => { captured = appendTail(captured, chunk); });
      input.pipe(output, { end: false });
    }

    const forwardSignal = (sig) => {
      try {
        child.kill(sig);
      } catch {
        // Ignore if child already exited.
      }
    };
    const onSigInt = () => forwardSignal('SIGINT');
    const onSigTerm = () => forwardSignal('SIGTERM');
    process.on('SIGINT', onSigInt);
    process.on('SIGTERM', onSigTerm);

    const cleanup = () => {
      process.off('SIGINT', onSigInt);
      process.off('SIGTERM', onSigTerm);
    };

    child.on('error', (err) => {
      cleanup();
      reject(err);
    });

    child.on('close', (code, signal) => {
      cleanup();
      const exitCode = typeof code === 'number' ? code : (signal ? 128 : 1);
      if (exitCode !== 0 && scriptPath && skillDir) {
        const hint = detectSetupHint(captured, scriptPath, skillDir);
        if (hint) {
          stderr.write(`\n${hint}\n`);
        }
      }
      resolve(exitCode);
    });
  });
}
