import * as fs from 'node:fs';
import * as path from 'node:path';
import * as zlib from 'node:zlib';

const TAR_BLOCK_SIZE = 512;

function readCString(buf, start, length) {
  const slice = buf.subarray(start, start + length);
  const zeroIdx = slice.indexOf(0);
  const raw = zeroIdx === -1 ? slice : slice.subarray(0, zeroIdx);
  return raw.toString('utf8');
}

function parseOctal(buf, start, length) {
  const raw = readCString(buf, start, length).trim();
  if (!raw) return 0;
  if ((buf[start] & 0x80) !== 0) {
    // GNU base-256 big-endian integer
    let val = 0n;
    for (let i = 1; i < length; i++) {
      val = (val << 8n) | BigInt(buf[start + i]);
    }
    return Number(val);
  }
  const parsed = Number.parseInt(raw, 8);
  if (!Number.isFinite(parsed) || parsed < 0) {
    throw new Error(`Invalid tar octal field: "${raw}"`);
  }
  return parsed;
}

function isZeroBlock(buf, offset) {
  for (let i = 0; i < TAR_BLOCK_SIZE; i++) {
    if (buf[offset + i] !== 0) return false;
  }
  return true;
}

function parsePaxHeaders(text) {
  const records = {};
  let pos = 0;
  while (pos < text.length) {
    const spaceIdx = text.indexOf(' ', pos);
    if (spaceIdx === -1) break;
    const len = Number.parseInt(text.slice(pos, spaceIdx), 10);
    if (!Number.isFinite(len) || len <= 0) break;
    const recordEnd = pos + len;
    const body = text.slice(spaceIdx + 1, recordEnd - 1);
    const eqIdx = body.indexOf('=');
    if (eqIdx !== -1) {
      records[body.slice(0, eqIdx)] = body.slice(eqIdx + 1);
    }
    pos = recordEnd;
  }
  return records;
}

function normalizeEntryName(name) {
  const normalized = name.replace(/\\/g, '/').replace(/^\.\//, '');
  if (!normalized || normalized.startsWith('/') || normalized.split('/').includes('..')) {
    return null;
  }
  return normalized;
}

/**
 * Extract a single named file from a `.tar.gz` buffer without external `tar` binaries.
 * Rejects unsafe entry paths and returns the matched file's Buffer.
 */
export function extractFileFromTarGz(tarGzBuffer, targetBasename) {
  let tarBuf;
  try {
    tarBuf = zlib.gunzipSync(tarGzBuffer);
  } catch (err) {
    throw new Error(`Failed to decompress gzip archive: ${err instanceof Error ? err.message : String(err)}`);
  }

  let offset = 0;
  let pendingLongName = null;
  let pendingPax = null;

  while (offset + TAR_BLOCK_SIZE <= tarBuf.length) {
    if (isZeroBlock(tarBuf, offset)) {
      offset += TAR_BLOCK_SIZE;
      continue;
    }

    const header = tarBuf.subarray(offset, offset + TAR_BLOCK_SIZE);
    const rawName = readCString(header, 0, 100);
    const prefix = readCString(header, 345, 155);
    const typeFlag = String.fromCharCode(header[156]);
    let size = parseOctal(header, 124, 12);

    const dataStart = offset + TAR_BLOCK_SIZE;
    const dataEnd = dataStart + size;
    if (dataEnd > tarBuf.length) {
      throw new Error(`Truncated tar entry "${rawName}" (need ${size} bytes)`);
    }

    const data = tarBuf.subarray(dataStart, dataEnd);
    const paddedSize = Math.ceil(size / TAR_BLOCK_SIZE) * TAR_BLOCK_SIZE;
    offset = dataStart + paddedSize;

    if (typeFlag === 'L') {
      pendingLongName = readCString(data, 0, data.length);
      continue;
    }
    if (typeFlag === 'x' || typeFlag === 'g') {
      pendingPax = parsePaxHeaders(data.toString('utf8'));
      continue;
    }

    let fullName = pendingLongName || (prefix ? `${prefix}/${rawName}` : rawName);
    if (pendingPax?.path) {
      fullName = pendingPax.path;
    }
    if (pendingPax?.size) {
      const paxSize = Number.parseInt(pendingPax.size, 10);
      if (Number.isFinite(paxSize) && paxSize >= 0) {
        size = paxSize;
      }
    }
    pendingLongName = null;
    pendingPax = null;

    const isRegularFile = typeFlag === '0' || typeFlag === '\0';
    if (!isRegularFile) continue;

    const safeName = normalizeEntryName(fullName);
    if (!safeName) continue;

    const base = path.posix.basename(safeName);
    if (base === targetBasename) {
      return Buffer.from(data.subarray(0, size));
    }
  }

  throw new Error(`Archive did not contain expected binary "${targetBasename}"`);
}

/**
 * Create a single-file POSIX ustar `.tar.gz` archive buffer (used by tests and offline bundling).
 */
export function createSingleFileTarGz(fileName, contentBuffer, mode = 0o755) {
  const header = Buffer.alloc(TAR_BLOCK_SIZE, 0);
  const nameBytes = Buffer.from(fileName, 'utf8');
  if (nameBytes.length > 100) {
    throw new Error(`Tar entry name too long for ustar header: ${fileName}`);
  }
  nameBytes.copy(header, 0);
  header.write(`${mode.toString(8).padStart(7, '0')}\0`, 100, 'ascii');
  header.write('0000000\0', 108, 'ascii');
  header.write('0000000\0', 116, 'ascii');
  header.write(`${contentBuffer.length.toString(8).padStart(11, '0')}\0`, 124, 'ascii');
  header.write(`${Math.floor(Date.now() / 1000).toString(8).padStart(11, '0')}\0`, 136, 'ascii');
  header.fill(0x20, 148, 156);
  header.write('0', 156, 'ascii');
  header.write('ustar\0', 257, 'ascii');
  header.write('00', 263, 'ascii');

  let checksum = 0;
  for (let i = 0; i < TAR_BLOCK_SIZE; i++) {
    checksum += header[i];
  }
  header.write(`${checksum.toString(8).padStart(6, '0')}\0 `, 148, 'ascii');

  const padLen = (TAR_BLOCK_SIZE - (contentBuffer.length % TAR_BLOCK_SIZE)) % TAR_BLOCK_SIZE;
  const tar = Buffer.concat([header, contentBuffer, Buffer.alloc(padLen, 0), Buffer.alloc(TAR_BLOCK_SIZE * 2, 0)]);
  return zlib.gzipSync(tar);
}

export function isTarGzFile(filePath) {
  const fd = fs.openSync(filePath, 'r');
  try {
    const magic = Buffer.alloc(2);
    const bytesRead = fs.readSync(fd, magic, 0, 2, 0);
    return bytesRead === 2 && magic[0] === 0x1f && magic[1] === 0x8b;
  } finally {
    fs.closeSync(fd);
  }
}
