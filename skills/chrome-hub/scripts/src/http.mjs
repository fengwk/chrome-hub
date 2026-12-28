import * as http from 'node:http';
import * as https from 'node:https';
import * as net from 'node:net';
import * as tls from 'node:tls';

const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);

function ipv4ToInt(ip) {
  const parts = ip.split('.').map((p) => Number.parseInt(p, 10));
  if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) {
    return null;
  }
  return (((parts[0] << 24) >>> 0) + (parts[1] << 16) + (parts[2] << 8) + parts[3]) >>> 0;
}

function matchesCidr(ip, entry) {
  const slash = entry.indexOf('/');
  if (slash === -1) return false;
  const ipNum = ipv4ToInt(ip);
  const baseNum = ipv4ToInt(entry.slice(0, slash));
  const prefix = Number.parseInt(entry.slice(slash + 1), 10);
  if (ipNum === null || baseNum === null || !Number.isInteger(prefix) || prefix < 0 || prefix > 32) {
    return false;
  }
  const mask = prefix === 0 ? 0 : (~((1 << (32 - prefix)) - 1)) >>> 0;
  return (ipNum & mask) === (baseNum & mask);
}

export function shouldBypassProxy(hostname, noProxyRaw) {
  const raw = String(noProxyRaw || '').trim();
  if (!raw) return false;
  const host = String(hostname || '').toLowerCase().replace(/^\[|\]$/g, '');
  const isV4 = net.isIPv4(host);

  for (const part of raw.split(',')) {
    const token = part.trim().toLowerCase();
    if (!token) continue;
    if (token === '*') return true;
    if (isV4 && token.includes('/') && matchesCidr(host, token)) return true;

    const entry = token.replace(/:\d+$/, '').replace(/^\[|\]$/g, '');
    if (!entry) continue;
    if (entry.startsWith('.')) {
      const bare = entry.slice(1);
      if (host === bare || host.endsWith(entry)) return true;
    } else if (host === entry || host.endsWith(`.${entry}`)) {
      return true;
    }
  }
  return false;
}

export function resolveProxyUrl(targetUrl, env = process.env) {
  const noProxy = env.NO_PROXY ?? env.no_proxy ?? '';
  if (shouldBypassProxy(targetUrl.hostname, noProxy)) {
    return null;
  }
  const rawProxy = targetUrl.protocol === 'https:'
    ? (env.HTTPS_PROXY || env.https_proxy || env.HTTP_PROXY || env.http_proxy || '').trim()
    : (env.HTTP_PROXY || env.http_proxy || '').trim();
  if (!rawProxy) return null;

  const normalized = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(rawProxy) ? rawProxy : `http://${rawProxy}`;
  const parsed = new URL(normalized);
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    throw new Error(
      `Unsupported proxy protocol "${parsed.protocol}" in ${rawProxy}; use an HTTP proxy (http://host:port) or configure a mirror env override`,
    );
  }
  return parsed;
}

function buildProxyAuthHeader(proxyUrl) {
  if (!proxyUrl.username && !proxyUrl.password) return null;
  const user = decodeURIComponent(proxyUrl.username || '');
  const pass = decodeURIComponent(proxyUrl.password || '');
  return `Basic ${Buffer.from(`${user}:${pass}`, 'utf8').toString('base64')}`;
}

function requestOnce(targetUrl, { headers = {}, env = process.env, timeoutMs = 120_000 }) {
  const proxyUrl = resolveProxyUrl(targetUrl, env);

  return new Promise((resolve, reject) => {
    let settled = false;
    let activeReq = null;
    let activeConnect = null;
    let activeSocket = null;

    const fail = (err) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      try { activeReq?.destroy(); } catch {}
      try { activeConnect?.destroy(); } catch {}
      try { activeSocket?.destroy(); } catch {}
      reject(err);
    };

    const done = (result) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
    };

    const timer = setTimeout(() => {
      fail(new Error(`Timed out after ${Math.round(timeoutMs / 1000)}s requesting ${targetUrl.toString()}`));
    }, timeoutMs);

    const handleResponse = (res) => {
      const chunks = [];
      res.on('data', (chunk) => chunks.push(chunk));
      res.on('end', () => {
        const body = Buffer.concat(chunks);
        done({
          status: res.statusCode || 0,
          headers: res.headers,
          body,
          ok: (res.statusCode || 0) >= 200 && (res.statusCode || 0) < 300,
          text: () => body.toString('utf8'),
          json: () => JSON.parse(body.toString('utf8')),
        });
      });
      res.on('error', fail);
    };

    if (!proxyUrl) {
      const transport = targetUrl.protocol === 'https:' ? https : http;
      activeReq = transport.request(targetUrl, { method: 'GET', headers }, handleResponse);
      activeReq.on('error', fail);
      activeReq.end();
      return;
    }

    const proxyAuth = buildProxyAuthHeader(proxyUrl);
    const proxyTransport = proxyUrl.protocol === 'https:' ? https : http;
    const proxyPort = proxyUrl.port ? Number(proxyUrl.port) : (proxyUrl.protocol === 'https:' ? 443 : 80);

    if (targetUrl.protocol === 'http:') {
      const reqHeaders = { ...headers, Host: targetUrl.host };
      if (proxyAuth) reqHeaders['Proxy-Authorization'] = proxyAuth;
      activeReq = proxyTransport.request(
        {
          hostname: proxyUrl.hostname,
          port: proxyPort,
          method: 'GET',
          path: targetUrl.toString(),
          headers: reqHeaders,
        },
        handleResponse,
      );
      activeReq.on('error', fail);
      activeReq.end();
      return;
    }

    // HTTPS target through HTTP/HTTPS proxy via CONNECT tunnel.
    const targetPort = targetUrl.port ? Number(targetUrl.port) : 443;
    const authority = `${targetUrl.hostname}:${targetPort}`;
    const connectHeaders = { Host: authority };
    if (proxyAuth) connectHeaders['Proxy-Authorization'] = proxyAuth;

    activeConnect = proxyTransport.request({
      hostname: proxyUrl.hostname,
      port: proxyPort,
      method: 'CONNECT',
      path: authority,
      headers: connectHeaders,
      agent: false,
    });

    activeConnect.on('connect', (proxyRes, socket, head) => {
      activeSocket = socket;
      if (proxyRes.statusCode !== 200) {
        fail(new Error(`Proxy CONNECT to ${authority} failed with HTTP ${proxyRes.statusCode}`));
        return;
      }
      if (head && head.length > 0) {
        socket.unshift(head);
      }
      const tunnelAgent = new https.Agent({ keepAlive: false });
      tunnelAgent.createConnection = () => tls.connect({ socket, servername: targetUrl.hostname });
      activeReq = https.request(
        {
          hostname: targetUrl.hostname,
          port: targetPort,
          path: `${targetUrl.pathname}${targetUrl.search}`,
          method: 'GET',
          headers,
          agent: tunnelAgent,
        },
        handleResponse,
      );
      activeReq.on('error', fail);
      activeReq.end();
    });

    activeConnect.on('error', fail);
    activeConnect.end();
  });
}

function stripAuthHeader(headers) {
  const next = {};
  for (const [k, v] of Object.entries(headers || {})) {
    if (k.toLowerCase() === 'authorization') continue;
    next[k] = v;
  }
  return next;
}

export async function httpGet(url, {
  headers = {},
  env = process.env,
  timeoutMs = 120_000,
  maxRedirects = 8,
} = {}) {
  let currentUrl = new URL(url);
  let currentHeaders = { ...headers };

  for (let hop = 0; hop <= maxRedirects; hop++) {
    const res = await requestOnce(currentUrl, { headers: currentHeaders, env, timeoutMs });
    const location = res.headers?.location;
    if (REDIRECT_STATUSES.has(res.status) && location) {
      if (hop === maxRedirects) {
        throw new Error(`Too many redirects (${maxRedirects}) requesting ${url}`);
      }
      const nextUrl = new URL(location, currentUrl);
      if (nextUrl.origin !== currentUrl.origin) {
        currentHeaders = stripAuthHeader(currentHeaders);
      }
      currentUrl = nextUrl;
      continue;
    }
    return res;
  }
  throw new Error(`Unexpected redirect loop requesting ${url}`);
}
