// Embedded declarative Playwright replay runner for agy-sdlc.
// Executes pure-data .pw.json flows without evaluating arbitrary user/LLM JS.
// Exit codes:
//   0 = flow passed (Green)
//   1 = deterministic assertion/interaction failure (Red)
//   2 = harness/infrastructure error (missing playwright/chromium, bad env, setup/crash)
//   3 = repro setup_steps failure before reaching bug assertions

import crypto from "node:crypto";
import dns from "node:dns";
import fs from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import net from "node:net";
import path from "node:path";
import { pathToFileURL } from "node:url";

class ReplayInfraError extends Error {
  constructor(message) {
    super(message);
    this.name = "ReplayInfraError";
  }
}

class ReplaySetupError extends Error {
  constructor(message) {
    super(message);
    this.name = "ReplaySetupError";
  }
}

const EXIT_OK = 0;
const EXIT_RED = 1;
const EXIT_INFRA = 2;
const EXIT_SETUP_FAILED = 3;

const MAX_DIAG_ENTRIES = 100;
const MAX_DIAG_ITEM_CHARS = 2048;
const MAX_DIAG_TOTAL_BYTES = 192 * 1024;

function stripURLSecrets(raw) {
  try {
    const u = new URL(raw);
    u.username = "";
    u.password = "";
    u.search = "";
    u.hash = "";
    return u.toString();
  } catch {
    return String(raw || "").split("?")[0].split("#")[0];
  }
}

function parseViewport(raw) {
  const m = /^(\d+)[xX](\d+)$/.exec((raw || "").trim());
  if (!m) {
    return { width: 1280, height: 720 };
  }
  const width = Number(m[1]);
  const height = Number(m[2]);
  if (width < 320 || width > 3840 || height < 320 || height > 2160) {
    return { width: 1280, height: 720 };
  }
  return { width, height };
}

function parseAllowedOrigins(raw) {
  const set = new Set();
  for (const item of (raw || "").split(",")) {
    const trimmed = item.trim();
    if (!trimmed) continue;
    try {
      set.add(new URL(trimmed).origin.toLowerCase());
    } catch {
      // ignore invalid entries
    }
  }
  return set;
}

function resolveStepURL(raw, baseURL) {
  return new URL(raw, baseURL).toString();
}

function isOriginAllowed(rawURL, allowedSet) {
  if (rawURL === "about:blank" || rawURL.startsWith("data:") || rawURL.startsWith("blob:")) {
    return true;
  }
  try {
    const u = new URL(rawURL);
    if (u.protocol !== "http:" && u.protocol !== "https:") {
      return false;
    }
    return allowedSet.has(u.origin.toLowerCase());
  } catch {
    return false;
  }
}

function isWebSocketOriginAllowed(rawURL, allowedSet) {
  try {
    const u = new URL(rawURL);
    if (u.protocol === "ws:") {
      u.protocol = "http:";
    } else if (u.protocol === "wss:") {
      u.protocol = "https:";
    } else {
      return false;
    }
    return allowedSet.has(u.origin.toLowerCase());
  } catch {
    return false;
  }
}

function parseConnectAuthority(authority) {
  const raw = String(authority || "").trim();
  if (!raw) return null;
  let host = "";
  let portStr = "";
  if (raw.startsWith("[")) {
    const end = raw.indexOf("]");
    if (end < 0 || raw[end + 1] !== ":") return null;
    host = raw.slice(1, end);
    portStr = raw.slice(end + 2);
  } else {
    const colon = raw.lastIndexOf(":");
    if (colon <= 0) return null;
    host = raw.slice(0, colon);
    portStr = raw.slice(colon + 1);
  }
  const port = Number(portStr);
  if (!Number.isInteger(port) || port < 1 || port > 65535) return null;
  return { host, port };
}

function isConnectTargetAllowed(host, port, allowedSet) {
  const hostPart = host.includes(":") ? `[${host}]` : host;
  for (const scheme of ["https", "http"]) {
    try {
      const origin = new URL(`${scheme}://${hostPart}:${port}`).origin.toLowerCase();
      if (allowedSet.has(origin)) {
        return true;
      }
    } catch {
      // ignore invalid authority
    }
  }
  return false;
}

function createDiagnosticsRecorder(targetURL) {
  const data = {
    target_url: stripURLSecrets(targetURL),
    console_errors: [],
    page_errors: [],
    failed_requests: [],
    blocked_requests: [],
    auth_errors: [],
    not_found_navigations: [],
  };
  const counts = {
    consoleErrors: 0,
    pageErrors: 0,
    failedRequests: 0,
    blockedRequests: 0,
    authErrors: 0,
    notFoundNavigations: 0,
  };
  let retainedBytes = 0;

  function clipText(val) {
    const s = String(val ?? "");
    return s.length > MAX_DIAG_ITEM_CHARS ? s.slice(0, MAX_DIAG_ITEM_CHARS) : s;
  }

  function appendBounded(list, item) {
    if (list.length >= MAX_DIAG_ENTRIES || retainedBytes >= MAX_DIAG_TOTAL_BYTES) {
      return;
    }
    const size = Buffer.byteLength(JSON.stringify(item), "utf8");
    if (retainedBytes + size > MAX_DIAG_TOTAL_BYTES) {
      return;
    }
    retainedBytes += size;
    list.push(item);
  }

  return {
    data,
    counts,
    addConsoleError(text) {
      counts.consoleErrors++;
      appendBounded(data.console_errors, clipText(text));
    },
    addPageError(text) {
      counts.pageErrors++;
      appendBounded(data.page_errors, clipText(text));
    },
    addFailedRequest(entry) {
      counts.failedRequests++;
      const clean = {
        url: clipText(stripURLSecrets(entry.url)),
        method: clipText(entry.method || "GET"),
      };
      if (entry.status) clean.status = entry.status;
      if (entry.failure) clean.failure = clipText(entry.failure);
      appendBounded(data.failed_requests, clean);
    },
    addBlockedRequest(url, method) {
      counts.blockedRequests++;
      appendBounded(data.blocked_requests, {
        url: clipText(stripURLSecrets(url)),
        method: clipText(method || "GET"),
      });
    },
    addAuthError(entry) {
      counts.authErrors++;
      appendBounded(data.auth_errors, {
        url: clipText(stripURLSecrets(entry.url)),
        method: clipText(entry.method || "GET"),
        status: entry.status,
      });
    },
    addNotFoundNavigation(entry) {
      counts.notFoundNavigations++;
      appendBounded(data.not_found_navigations, {
        url: clipText(stripURLSecrets(entry.url)),
        method: clipText(entry.method || "GET"),
        status: entry.status,
      });
    },
  };
}

function isAllowedDestinationIP(rawIP) {
  const ip = String(rawIP || "").trim().toLowerCase().split("%")[0];
  if (!ip) return false;
  if (net.isIPv4(ip)) {
    const parts = ip.split(".").map(Number);
    if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) {
      return false;
    }
    const [a, b] = parts;
    // Reject unspecified (0.0.0.0/8), link-local/IMDS (169.254.0.0/16), multicast/reserved (224.0.0.0/4+).
    if (a === 0 || (a === 169 && b === 254) || a >= 224) {
      return false;
    }
    return true;
  }
  if (net.isIPv6(ip)) {
    if (ip.startsWith("::ffff:")) {
      const mapped = ip.slice("::ffff:".length);
      if (net.isIPv4(mapped)) {
        return isAllowedDestinationIP(mapped);
      }
      // Hex IPv4-mapped form (e.g., ::ffff:a9fe:a9fe or ::ffff:0:0).
      const hexParts = mapped.split(":");
      if (hexParts.length === 2) {
        const hi = parseInt(hexParts[0], 16);
        const lo = parseInt(hexParts[1], 16);
        if (Number.isInteger(hi) && Number.isInteger(lo)) {
          return isAllowedDestinationIP(`${(hi >> 8) & 255}.${hi & 255}.${(lo >> 8) & 255}.${lo & 255}`);
        }
      }
      return false;
    }
    // Expand compressed IPv6 to 8 16-bit groups for exact range checks.
    const halves = ip.split("::");
    if (halves.length > 2) return false;
    const left = halves[0] ? halves[0].split(":") : [];
    const right = halves.length === 2 && halves[1] ? halves[1].split(":") : [];
    const missing = 8 - (left.length + right.length);
    if (missing < 0 || (halves.length === 1 && missing !== 0)) return false;
    const groups = [...left, ...Array(missing).fill("0"), ...right].map((g) => parseInt(g, 16));
    if (groups.length !== 8 || groups.some((n) => !Number.isInteger(n) || n < 0 || n > 0xffff)) {
      return false;
    }
    // Unspecified (::)
    if (groups.every((g) => g === 0)) return false;
    // Link-local fe80::/10 or multicast ff00::/8
    if ((groups[0] & 0xffc0) === 0xfe80 || (groups[0] & 0xff00) === 0xff00) return false;
    // AWS IMDSv6 fd00:ec2::254
    if (
      groups[0] === 0xfd00 &&
      groups[1] === 0x0ec2 &&
      groups[2] === 0 &&
      groups[3] === 0 &&
      groups[4] === 0 &&
      groups[5] === 0 &&
      groups[6] === 0 &&
      groups[7] === 0x0254
    ) {
      return false;
    }
    return true;
  }
  return false;
}

function validatedLookup(hostname, options, callback) {
  let opts = options;
  let cb = callback;
  if (typeof opts === "function") {
    cb = opts;
    opts = {};
  }
  const cleanHost = String(hostname || "").replace(/^\[|\]$/g, "");
  const wantAll = Boolean(opts && opts.all);
  dns.lookup(cleanHost, { ...(opts || {}), all: true }, (err, addrs) => {
    if (err) {
      cb(err);
      return;
    }
    const list = Array.isArray(addrs) ? addrs : [];
    const allowed = list.filter((entry) => entry && isAllowedDestinationIP(entry.address));
    if (allowed.length === 0 || allowed.length !== list.length) {
      const blockedErr = new Error("destination IP blocked by origin policy");
      blockedErr.code = "EAGY_IP_BLOCKED";
      cb(blockedErr);
      return;
    }
    if (wantAll) {
      cb(null, allowed);
    } else {
      cb(null, allowed[0].address, allowed[0].family);
    }
  });
}

function startOriginProxy(allowedOrigins, diag, policyMarker, proxyErrMarker) {
  return new Promise((resolve, reject) => {
    const activeSockets = new Set();
    const proxyState = {
      tunnelError: "",
      transportError: "",
    };
    const trackSocket = (sock) => {
      activeSockets.add(sock);
      sock.once("close", () => activeSockets.delete(sock));
    };
    const pairSockets = (a, b) => {
      trackSocket(a);
      trackSocket(b);
      a.on("error", () => b.destroy());
      b.on("error", () => a.destroy());
      a.on("close", () => b.destroy());
      b.on("close", () => a.destroy());
    };

    const server = http.createServer((clientReq, clientRes) => {
      let targetStr = clientReq.url || "";
      if (!targetStr.startsWith("http://") && !targetStr.startsWith("https://")) {
        const hostHdr = clientReq.headers.host || "";
        targetStr = hostHdr ? `http://${hostHdr}${targetStr}` : "";
      }
      if (!isOriginAllowed(targetStr, allowedOrigins)) {
        diag.addBlockedRequest(targetStr, clientReq.method);
        clientRes.writeHead(403, {
          "content-type": "text/plain",
          "x-agy-policy-blocked": policyMarker,
        });
        clientRes.end("blocked by origin policy");
        return;
      }

      let targetURL;
      try {
        targetURL = new URL(targetStr);
      } catch {
        clientRes.writeHead(400);
        clientRes.end();
        return;
      }
      if (targetURL.protocol !== "http:") {
        clientRes.writeHead(403, {
          "content-type": "text/plain",
          "x-agy-policy-blocked": policyMarker,
        });
        clientRes.end("blocked by origin policy");
        return;
      }

      const headers = { ...clientReq.headers };
      delete headers["proxy-connection"];
      const upstreamReq = http.request(
        targetURL,
        {
          method: clientReq.method,
          headers,
          lookup: validatedLookup,
        },
        (upstreamRes) => {
          const status = upstreamRes.statusCode || 502;
          if (status >= 300 && status < 400 && upstreamRes.headers.location) {
            let dest = "";
            try {
              dest = new URL(upstreamRes.headers.location, targetURL.toString()).toString();
            } catch {
              dest = "";
            }
            if (!dest || !isOriginAllowed(dest, allowedOrigins)) {
              diag.addBlockedRequest(dest || upstreamRes.headers.location, clientReq.method);
              upstreamRes.destroy();
              clientRes.writeHead(403, {
                "content-type": "text/plain",
                "x-agy-policy-blocked": policyMarker,
              });
              clientRes.end("redirect blocked by origin policy");
              return;
            }
          }
          clientRes.writeHead(status, upstreamRes.headers);
          upstreamRes.pipe(clientRes);
        }
      );

      upstreamReq.on("error", (err) => {
        if (!clientRes.headersSent) {
          if (err && err.code === "EAGY_IP_BLOCKED") {
            diag.addBlockedRequest(targetStr, clientReq.method);
            clientRes.writeHead(403, {
              "content-type": "text/plain",
              "x-agy-policy-blocked": policyMarker,
            });
            clientRes.end("destination IP blocked by origin policy");
          } else {
            clientRes.writeHead(502, {
              "content-type": "text/plain",
              "x-agy-proxy-error": proxyErrMarker,
            });
            clientRes.end("proxy upstream connection failed");
          }
        } else {
          clientRes.end();
        }
      });
      clientReq.on("aborted", () => upstreamReq.destroy());
      clientReq.pipe(upstreamReq);
    });

    server.on("upgrade", (req, clientSocket, head) => {
      let targetStr = req.url || "";
      if (!targetStr.startsWith("http://") && !targetStr.startsWith("https://")) {
        const hostHdr = req.headers.host || "";
        targetStr = hostHdr ? `http://${hostHdr}${targetStr}` : "";
      }
      if (!isOriginAllowed(targetStr, allowedOrigins)) {
        diag.addBlockedRequest(targetStr, "UPGRADE");
        clientSocket.write("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n");
        clientSocket.destroy();
        return;
      }
      let targetURL;
      try {
        targetURL = new URL(targetStr);
      } catch {
        clientSocket.destroy();
        return;
      }
      if (targetURL.protocol !== "http:") {
        clientSocket.write("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n");
        clientSocket.destroy();
        return;
      }
      const host = targetURL.hostname.replace(/^\[|\]$/g, "");
      const port = Number(targetURL.port) || 80;
      const upstream = net.connect({ host, port, lookup: validatedLookup }, () => {
        const reqPath = targetURL.pathname + targetURL.search;
        let rawReq = `${req.method || "GET"} ${reqPath} HTTP/1.1\r\n`;
        for (let i = 0; i < req.rawHeaders.length; i += 2) {
          const k = req.rawHeaders[i];
          const v = req.rawHeaders[i + 1];
          if (k.toLowerCase() === "proxy-connection") continue;
          rawReq += `${k}: ${v}\r\n`;
        }
        rawReq += "\r\n";
        upstream.write(rawReq);
        if (head && head.length > 0) {
          upstream.write(head);
        }
        upstream.pipe(clientSocket);
        clientSocket.pipe(upstream);
      });
      pairSockets(upstream, clientSocket);
    });

    server.on("connect", (req, clientSocket, head) => {
      const parsed = parseConnectAuthority(req.url);
      if (!parsed || !isConnectTargetAllowed(parsed.host, parsed.port, allowedOrigins)) {
        diag.addBlockedRequest(`https://${req.url || ""}`, "CONNECT");
        proxyState.tunnelError = `origin blocked for CONNECT ${stripURLSecrets(`https://${req.url || ""}`)}`;
        clientSocket.write("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n");
        clientSocket.destroy();
        return;
      }
      const upstream = net.connect({ host: parsed.host, port: parsed.port, lookup: validatedLookup }, () => {
        clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        if (head && head.length > 0) {
          upstream.write(head);
        }
        upstream.pipe(clientSocket);
        clientSocket.pipe(upstream);
      });
      upstream.on("error", (err) => {
        if (err && err.code === "EAGY_IP_BLOCKED") {
          diag.addBlockedRequest(`https://${req.url || ""}`, "CONNECT");
          proxyState.tunnelError = "CONNECT destination IP blocked by origin policy";
        } else {
          proxyState.tunnelError = `proxy CONNECT upstream failed: ${err?.message || "connection error"}`;
        }
        clientSocket.destroy();
      });
      pairSockets(upstream, clientSocket);
    });

    server.on("connection", trackSocket);
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      if (!addr || typeof addr === "string") {
        server.close();
        reject(new Error("failed to bind local origin proxy"));
        return;
      }
      const close = () =>
        new Promise((done) => {
          for (const sock of activeSockets) {
            sock.destroy();
          }
          if (typeof server.closeAllConnections === "function") {
            server.closeAllConnections();
          }
          const timer = setTimeout(done, 1000);
          timer.unref?.();
          server.close(() => {
            clearTimeout(timer);
            done();
          });
        });
      resolve({ server, url: `http://127.0.0.1:${addr.port}`, state: proxyState, close });
    });
  });
}

function urlMatches(curRaw, wantRaw, baseURL) {
  try {
    const cur = new URL(curRaw);
    const want = new URL(wantRaw, baseURL);
    if (cur.origin.toLowerCase() !== want.origin.toLowerCase()) {
      return false;
    }
    if (cur.pathname !== want.pathname) {
      return false;
    }
    if (want.search && cur.search !== want.search) {
      return false;
    }
    if (want.hash && cur.hash !== want.hash) {
      return false;
    }
    return true;
  } catch {
    return false;
  }
}

function resolveLocator(page, loc) {
  if (!loc || typeof loc !== "object") {
    throw new Error("step missing locator");
  }
  if (loc.role) {
    const opts = {};
    if (loc.name) opts.name = loc.name;
    if (typeof loc.exact === "boolean") opts.exact = loc.exact;
    return page.getByRole(loc.role, opts);
  }
  if (loc.label) {
    return page.getByLabel(loc.label, { exact: Boolean(loc.exact) });
  }
  if (loc.placeholder) {
    return page.getByPlaceholder(loc.placeholder, { exact: Boolean(loc.exact) });
  }
  if (loc.text) {
    return page.getByText(loc.text, { exact: Boolean(loc.exact) });
  }
  if (loc.test_id) {
    return page.getByTestId(loc.test_id);
  }
  if (loc.css) {
    return page.locator(loc.css);
  }
  throw new Error("locator has no selector field");
}

function assertNoSymlinkComponent(baseDir, parts) {
  let cur = baseDir;
  for (const seg of parts) {
    cur = path.join(cur, seg);
    try {
      const st = fs.lstatSync(cur);
      if (st.isSymbolicLink()) {
        throw new Error("screenshot path traverses or targets a symlink");
      }
    } catch (err) {
      if (err && err.code === "ENOENT") {
        continue;
      }
      throw err;
    }
  }
}

function safeScreenshotPath(verifyDir, rawName) {
  let rel = String(rawName || "").trim();
  if (!rel || rel.startsWith("/") || rel.includes("\\")) {
    throw new Error("unsafe screenshot path");
  }
  if (!rel.toLowerCase().endsWith(".png")) {
    rel += ".png";
  }
  const parts = rel.split("/");
  for (const seg of parts) {
    if (!seg || seg === "." || seg === ".." || !/^[a-zA-Z0-9._-]+$/.test(seg)) {
      throw new Error("unsafe screenshot path");
    }
  }
  const base = fs.realpathSync(verifyDir);
  const dst = path.resolve(base, ...parts);
  const check = path.relative(base, dst);
  if (!check || check.startsWith("..") || path.isAbsolute(check)) {
    throw new Error("screenshot path escapes verify directory");
  }
  assertNoSymlinkComponent(base, parts);
  fs.mkdirSync(path.dirname(dst), { recursive: true });
  assertNoSymlinkComponent(base, parts);
  return dst;
}

async function pollUntil(fn, timeoutMs, intervalMs = 100) {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (true) {
    try {
      await fn();
      return;
    } catch (err) {
      lastErr = err;
      if (Date.now() >= deadline) {
        throw lastErr;
      }
      await new Promise((r) => setTimeout(r, intervalMs));
    }
  }
}

function writeDiagnostics(diagFile, diagnostics) {
  if (!diagFile) return;
  try {
    fs.mkdirSync(path.dirname(diagFile), { recursive: true });
    fs.writeFileSync(diagFile, JSON.stringify(diagnostics, null, 2) + "\n", { mode: 0o600 });
  } catch {
    // best-effort diagnostics persistence
  }
}

function trustedNodeModuleRoots() {
  const candidates = [
    path.resolve(path.dirname(process.execPath), "..", "lib", "node_modules"),
  ];
  // Homebrew installs Node under <prefix>/Cellar/node[@ver]/<ver>/bin/node
  // while `npm install -g` writes to <prefix>/lib/node_modules.
  const cellarMatch = /^(.*)\/Cellar\/node(?:@[^/]+)?\/[^/]+\/bin\/node$/.exec(process.execPath);
  if (cellarMatch && cellarMatch[1]) {
    candidates.push(path.resolve(cellarMatch[1], "lib", "node_modules"));
  }
  const roots = [];
  for (const dir of candidates) {
    try {
      const real = fs.realpathSync(dir);
      if (!roots.includes(real)) {
        roots.push(real);
      }
    } catch {
      // ignore missing candidate root
    }
  }
  return roots;
}

async function loadPlaywright() {
  // Resolve Playwright strictly from the administrator-controlled Node
  // installation prefix (and Homebrew prefix for Cellar Node) and verify the
  // resolved realpath stays inside that root so ancestor directories around
  // temp staging paths are never searched.
  for (const trustedRoot of trustedNodeModuleRoots()) {
    const req = createRequire(path.join(trustedRoot, "__agy_resolve__.cjs"));
    for (const modName of ["playwright", "playwright-core"]) {
      try {
        const resolved = req.resolve(modName, { paths: [trustedRoot] });
        const realMod = fs.realpathSync(resolved);
        const rel = path.relative(trustedRoot, realMod);
        if (!rel || rel.startsWith("..") || path.isAbsolute(rel)) {
          continue;
        }
        const mod = await import(pathToFileURL(realMod).href);
        if (mod?.chromium) {
          return mod;
        }
        if (mod?.default?.chromium) {
          return mod.default;
        }
      } catch {
        // try next package name or root
      }
    }
  }
  return null;
}

async function navigateChecked(page, fullURL, timeout, allowedOrigins, policyMarker, proxyErrMarker, proxyState) {
  if (!isOriginAllowed(fullURL, allowedOrigins)) {
    throw new ReplayInfraError(`origin not allowed: ${stripURLSecrets(fullURL)}`);
  }
  proxyState.tunnelError = "";
  let res;
  try {
    res = await page.goto(fullURL, { waitUntil: "domcontentloaded", timeout });
  } catch (err) {
    if (proxyState.tunnelError) {
      throw new ReplayInfraError(proxyState.tunnelError);
    }
    throw err;
  }
  if (res && res.headers()["x-agy-policy-blocked"] === policyMarker) {
    throw new ReplayInfraError(`navigation blocked by origin policy: ${stripURLSecrets(fullURL)}`);
  }
  if (res && res.headers()["x-agy-proxy-error"] === proxyErrMarker) {
    throw new ReplayInfraError(`proxy upstream connection failed: ${stripURLSecrets(fullURL)}`);
  }
}

async function main() {
  const flowPath = process.argv[2];
  const targetURL = (process.env.AGY_TARGET_URL || "").trim();
  const allowedOrigins = parseAllowedOrigins(process.env.AGY_ALLOWED_ORIGINS || "");
  const verifyDir = (process.env.AGY_VERIFY_DIR || "").trim();
  const diagFile = (process.env.AGY_DIAGNOSTICS_FILE || "").trim();
  const viewport = parseViewport(process.env.AGY_VIEWPORT || "");

  if (!flowPath || !targetURL || allowedOrigins.size === 0) {
    console.error("playwright replay infra error: missing flow path, AGY_TARGET_URL, or AGY_ALLOWED_ORIGINS");
    process.exit(EXIT_INFRA);
  }

  let flow;
  try {
    flow = JSON.parse(fs.readFileSync(flowPath, "utf8"));
  } catch (err) {
    console.error(`playwright replay infra error: read/parse flow: ${err.message}`);
    process.exit(EXIT_INFRA);
  }

  const pw = await loadPlaywright();
  if (!pw) {
    console.error("playwright replay infra error: neither 'playwright' nor 'playwright-core' is installed in the trusted Node module prefix");
    process.exit(EXIT_INFRA);
  }

  const policyMarker = crypto.randomBytes(16).toString("hex");
  const proxyErrMarker = crypto.randomBytes(16).toString("hex");
  const diag = createDiagnosticsRecorder(targetURL);

  let proxy = null;
  let browser = null;
  let page = null;
  let exitCode = EXIT_OK;
  let closingBrowser = false;
  let browserCrashed = false;

  try {
    // Infrastructure setup phase: any failure here exits EXIT_INFRA (2) so
    // browser/proxy crashes are never misclassified as Red bug reproductions.
    try {
      proxy = await startOriginProxy(allowedOrigins, diag, policyMarker, proxyErrMarker);
      browser = await pw.chromium.launch({
        headless: true,
        args: [
          "--proxy-bypass-list=<-loopback>",
          "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
        ],
      });
      browser.on("disconnected", () => {
        if (!closingBrowser) {
          browserCrashed = true;
        }
      });

      const context = await browser.newContext({
        viewport: parseViewport(flow.viewport || `${viewport.width}x${viewport.height}`),
        proxy: { server: proxy.url },
        serviceWorkers: "block",
      });

      await context.route("**/*", (route) => {
        const reqURL = route.request().url();
        if (!isOriginAllowed(reqURL, allowedOrigins)) {
          diag.addBlockedRequest(reqURL, route.request().method());
          return route.abort("blockedbyclient");
        }
        return route.continue();
      });

      if (typeof context.routeWebSocket === "function") {
        await context.routeWebSocket(/.*/, (ws) => {
          if (!isWebSocketOriginAllowed(ws.url(), allowedOrigins)) {
            diag.addBlockedRequest(ws.url(), "WEBSOCKET");
            ws.close({ code: 1008, reason: "origin not allowed" });
            return;
          }
          ws.connectToServer();
        });
      }

      page = await context.newPage();
      page.on("crash", () => {
        browserCrashed = true;
      });
      page.on("console", (msg) => {
        if (msg.type() === "error") {
          diag.addConsoleError(msg.text());
        }
      });
      page.on("pageerror", (err) => {
        diag.addPageError(String(err?.message || err));
      });
      page.on("response", (res) => {
        if (res.headers()["x-agy-proxy-error"] === proxyErrMarker) {
          proxy.state.transportError = `proxy upstream transport error for ${stripURLSecrets(res.url())}`;
          return;
        }
        if (res.headers()["x-agy-policy-blocked"] === policyMarker) {
          return;
        }
        if (res.status() >= 500) {
          diag.addFailedRequest({
            url: res.url(),
            method: res.request().method(),
            status: res.status(),
          });
        } else if (res.status() === 401 || res.status() === 403) {
          diag.addAuthError({
            url: res.url(),
            method: res.request().method(),
            status: res.status(),
          });
        } else if (res.status() === 404 && res.request().isNavigationRequest()) {
          diag.addNotFoundNavigation({
            url: res.url(),
            method: res.request().method(),
            status: res.status(),
          });
        }
      });
      page.on("requestfailed", (req) => {
        const failure = req.failure()?.errorText || "requestfailed";
        if (failure.includes("ERR_BLOCKED_BY_CLIENT")) {
          return;
        }
        diag.addFailedRequest({
          url: req.url(),
          method: req.method(),
          failure,
        });
      });
    } catch (err) {
      console.error(`playwright replay infra error: browser setup failed: ${err?.message || err}`);
      exitCode = EXIT_INFRA;
    }

    async function runStep(step, idx, prefix) {
      const timeout = Number(step.timeout_ms) > 0 ? Number(step.timeout_ms) : 5000;
      const label = `${prefix}[${idx}] (${step.action})`;
      try {
        switch (step.action) {
          case "goto": {
            const full = resolveStepURL(step.url, targetURL);
            await navigateChecked(page, full, timeout, allowedOrigins, policyMarker, proxyErrMarker, proxy.state);
            break;
          }
          case "click":
            await resolveLocator(page, step.locator).first().click({ timeout });
            break;
          case "fill":
            await resolveLocator(page, step.locator).first().fill(String(step.value ?? ""), { timeout });
            break;
          case "type":
            await resolveLocator(page, step.locator).first().pressSequentially(String(step.value ?? ""), { timeout });
            break;
          case "press":
            if (step.locator) {
              await resolveLocator(page, step.locator).first().press(String(step.key), { timeout });
            } else {
              await page.keyboard.press(String(step.key));
            }
            break;
          case "select":
            await resolveLocator(page, step.locator).first().selectOption(String(step.value ?? ""), { timeout });
            break;
          case "check":
            await resolveLocator(page, step.locator).first().check({ timeout });
            break;
          case "uncheck":
            await resolveLocator(page, step.locator).first().uncheck({ timeout });
            break;
          case "hover":
            await resolveLocator(page, step.locator).first().hover({ timeout });
            break;
          case "wait_for":
            if (step.locator) {
              await resolveLocator(page, step.locator).first().waitFor({ state: "visible", timeout });
            }
            if (step.text) {
              await page.getByText(String(step.text)).first().waitFor({ state: "visible", timeout });
            }
            if (step.url) {
              const wantRaw = String(step.url);
              await pollUntil(async () => {
                const cur = page.url();
                if (!urlMatches(cur, wantRaw, targetURL)) {
                  throw new Error(`timed out waiting for URL matching ${JSON.stringify(wantRaw)}, got ${JSON.stringify(stripURLSecrets(cur))}`);
                }
              }, timeout);
            }
            if (!step.locator && !step.text && !step.url) {
              await page.waitForTimeout(Math.min(timeout, 5000));
            }
            break;
          case "expect_visible":
            await resolveLocator(page, step.locator).first().waitFor({ state: "visible", timeout });
            break;
          case "expect_hidden":
            await resolveLocator(page, step.locator).first().waitFor({ state: "hidden", timeout });
            break;
          case "expect_text": {
            const want = String(step.text ?? "");
            if (!step.locator) {
              await page.getByText(want).first().waitFor({ state: "visible", timeout });
              break;
            }
            const exact = Boolean(step.locator?.exact);
            const loc = resolveLocator(page, step.locator).first();
            await pollUntil(async () => {
              await loc.waitFor({ state: "visible", timeout: Math.min(timeout, 1000) });
              const actual = (await loc.innerText()) || "";
              const ok = exact ? actual.trim() === want.trim() : actual.includes(want);
              if (!ok) {
                throw new Error(`expected text ${JSON.stringify(want)}, got ${JSON.stringify(actual.slice(0, 200))}`);
              }
            }, timeout);
            break;
          }
          case "expect_url": {
            const wantRaw = String(step.url ?? "");
            await pollUntil(async () => {
              const cur = page.url();
              if (!urlMatches(cur, wantRaw, targetURL)) {
                throw new Error(`expected URL matching ${JSON.stringify(wantRaw)}, got ${JSON.stringify(stripURLSecrets(cur))}`);
              }
            }, timeout);
            break;
          }
          case "expect_no_console_errors": {
            const total = diag.counts.consoleErrors + diag.counts.pageErrors;
            if (total > 0) {
              const first = diag.data.console_errors.concat(diag.data.page_errors)[0] || "console/page error";
              throw new Error(`observed ${total} console/page error(s): ${first}`);
            }
            break;
          }
          case "expect_no_failed_requests": {
            if (proxy.state.transportError) {
              throw new ReplayInfraError(proxy.state.transportError);
            }
            const total = diag.counts.failedRequests;
            if (total > 0) {
              const first = diag.data.failed_requests[0];
              const detail = first ? `${first.method} ${first.url} (${first.status || first.failure})` : "failed request";
              throw new Error(`observed ${total} failed request(s): ${detail}`);
            }
            break;
          }
          case "screenshot": {
            if (!verifyDir) {
              throw new ReplayInfraError("AGY_VERIFY_DIR is not set");
            }
            try {
              const dst = safeScreenshotPath(verifyDir, step.path);
              await page.screenshot({ path: dst, fullPage: true });
            } catch (err) {
              throw new ReplayInfraError(`screenshot write failed: ${err?.message || err}`);
            }
            break;
          }
          default:
            throw new Error(`unsupported action ${JSON.stringify(step.action)}`);
        }
      } catch (err) {
        if (err instanceof ReplayInfraError) {
          throw new ReplayInfraError(`${label}: ${err.message}`);
        }
        if (prefix === "setup_step") {
          throw new ReplaySetupError(`${label}: ${err.message}`);
        }
        throw new Error(`${label}: ${err.message}`);
      }
    }

    // Flow execution phase: setup_steps failures exit EXIT_SETUP_FAILED (3),
    // deterministic assertion/step failures exit EXIT_RED (1), and browser
    // disconnects or page crashes exit EXIT_INFRA (2).
    if (exitCode === EXIT_OK) {
      try {
        if (flow.url) {
          const fullStart = resolveStepURL(flow.url, targetURL);
          try {
            await navigateChecked(page, fullStart, 15000, allowedOrigins, policyMarker, proxyErrMarker, proxy.state);
          } catch (err) {
            if (err instanceof ReplayInfraError) {
              throw err;
            }
            if (Array.isArray(flow.setup_steps) && flow.setup_steps.length > 0) {
              throw new ReplaySetupError(`flow.url: ${err.message}`);
            }
            throw err;
          }
        }

        const setupSteps = Array.isArray(flow.setup_steps) ? flow.setup_steps : [];
        for (let i = 0; i < setupSteps.length; i++) {
          await runStep(setupSteps[i], i, "setup_step");
        }

        const steps = Array.isArray(flow.steps) ? flow.steps : [];
        for (let i = 0; i < steps.length; i++) {
          await runStep(steps[i], i, "step");
        }
        console.log(`playwright replay passed (${setupSteps.length} setup step(s), ${steps.length} step(s))`);
      } catch (err) {
        if (err instanceof ReplayInfraError) {
          console.error(`playwright replay infra error: ${err.message}`);
          exitCode = EXIT_INFRA;
        } else if (browserCrashed || (browser && !browser.isConnected())) {
          console.error(`playwright replay infra error: browser crashed during replay: ${err.message}`);
          exitCode = EXIT_INFRA;
        } else if (err instanceof ReplaySetupError) {
          console.error(`playwright replay setup failed: ${err.message}`);
          exitCode = EXIT_SETUP_FAILED;
        } else {
          console.error(`playwright replay failed: ${err.message}`);
          exitCode = EXIT_RED;
        }
      }
    }
  } finally {
    if (page !== null) {
      writeDiagnostics(diagFile, diag.data);
    }
    if (browser) {
      closingBrowser = true;
      await browser.close().catch(() => {});
    }
    if (proxy?.close) {
      await proxy.close();
    }
  }

  process.exit(exitCode);
}

main().catch((err) => {
  console.error(`playwright replay infra error: ${err?.message || err}`);
  process.exit(EXIT_INFRA);
});
