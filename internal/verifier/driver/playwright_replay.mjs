// Embedded declarative Playwright replay runner for agy-sdlc.
// Executes pure-data .pw.json flows without evaluating arbitrary user/LLM JS.
// Exit codes:
//   0 = flow passed (Green)
//   1 = deterministic assertion/interaction failure (Red)
//   2 = harness/infrastructure error (missing playwright/chromium, bad env, setup failure)

import fs from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import net from "node:net";
import path from "node:path";
import { pathToFileURL } from "node:url";

const EXIT_OK = 0;
const EXIT_RED = 1;
const EXIT_INFRA = 2;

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

function startOriginProxy(allowedOrigins, diagnostics) {
  return new Promise((resolve, reject) => {
    const server = http.createServer((clientReq, clientRes) => {
      let targetStr = clientReq.url || "";
      if (!targetStr.startsWith("http://") && !targetStr.startsWith("https://")) {
        const hostHdr = clientReq.headers.host || "";
        targetStr = hostHdr ? `http://${hostHdr}${targetStr}` : "";
      }
      if (!isOriginAllowed(targetStr, allowedOrigins)) {
        diagnostics.blocked_requests.push({
          url: stripURLSecrets(targetStr),
          method: clientReq.method || "GET",
        });
        clientRes.writeHead(403, { "content-type": "text/plain" });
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
        clientRes.writeHead(403);
        clientRes.end();
        return;
      }

      const headers = { ...clientReq.headers };
      delete headers["proxy-connection"];
      const upstreamReq = http.request(
        {
          protocol: targetURL.protocol,
          hostname: targetURL.hostname,
          port: targetURL.port || 80,
          method: clientReq.method,
          path: targetURL.pathname + targetURL.search,
          headers,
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
              diagnostics.blocked_requests.push({
                url: stripURLSecrets(dest || upstreamRes.headers.location),
                method: clientReq.method || "GET",
              });
              upstreamRes.destroy();
              clientRes.writeHead(403, { "content-type": "text/plain" });
              clientRes.end("redirect blocked by origin policy");
              return;
            }
          }
          clientRes.writeHead(status, upstreamRes.headers);
          upstreamRes.pipe(clientRes);
        }
      );

      upstreamReq.on("error", () => {
        if (!clientRes.headersSent) {
          clientRes.writeHead(502);
        }
        clientRes.end();
      });
      clientReq.on("aborted", () => upstreamReq.destroy());
      clientReq.pipe(upstreamReq);
    });

    server.on("connect", (req, clientSocket, head) => {
      const parsed = parseConnectAuthority(req.url);
      if (!parsed || !isConnectTargetAllowed(parsed.host, parsed.port, allowedOrigins)) {
        diagnostics.blocked_requests.push({
          url: stripURLSecrets(`https://${req.url || ""}`),
          method: "CONNECT",
        });
        clientSocket.write("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n");
        clientSocket.destroy();
        return;
      }
      const upstream = net.connect(parsed.port, parsed.host, () => {
        clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        if (head && head.length > 0) {
          upstream.write(head);
        }
        upstream.pipe(clientSocket);
        clientSocket.pipe(upstream);
      });
      upstream.on("error", () => clientSocket.destroy());
      clientSocket.on("error", () => upstream.destroy());
    });

    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      if (!addr || typeof addr === "string") {
        server.close();
        reject(new Error("failed to bind local origin proxy"));
        return;
      }
      resolve({ server, url: `http://127.0.0.1:${addr.port}` });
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

async function loadPlaywright() {
  // Resolve only from Node's default search paths and the trusted Node
  // installation prefix — never from process.cwd() / verifyDir.
  const trustedPrefix = path.resolve(path.dirname(process.execPath), "..", "lib", "node_modules");
  for (const modName of ["playwright", "playwright-core"]) {
    try {
      const mod = await import(modName);
      if (mod?.chromium) {
        return mod;
      }
    } catch {
      // try trusted Node installation prefix below
    }
    try {
      const req = createRequire(path.join(trustedPrefix, "__agy_resolve__.cjs"));
      const resolved = req.resolve(modName);
      const mod = await import(pathToFileURL(resolved).href);
      if (mod?.chromium) {
        return mod;
      }
      if (mod?.default?.chromium) {
        return mod.default;
      }
    } catch {
      // try next package name
    }
  }
  return null;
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
    console.error("playwright replay infra error: neither 'playwright' nor 'playwright-core' Node package is installed");
    process.exit(EXIT_INFRA);
  }

  const diagnostics = {
    target_url: stripURLSecrets(targetURL),
    console_errors: [],
    page_errors: [],
    failed_requests: [],
    blocked_requests: [],
  };

  let proxy = null;
  let browser = null;
  let page = null;
  let exitCode = EXIT_OK;

  try {
    // Infrastructure setup phase: any failure here exits EXIT_INFRA (2) so
    // browser/proxy crashes are never misclassified as Red bug reproductions.
    try {
      proxy = await startOriginProxy(allowedOrigins, diagnostics);
      browser = await pw.chromium.launch({
        headless: true,
        args: ["--proxy-bypass-list=<-loopback>"],
      });
      const context = await browser.newContext({
        viewport: parseViewport(flow.viewport || `${viewport.width}x${viewport.height}`),
        proxy: { server: proxy.url },
        serviceWorkers: "block",
      });

      await context.route("**/*", (route) => {
        const reqURL = route.request().url();
        if (!isOriginAllowed(reqURL, allowedOrigins)) {
          diagnostics.blocked_requests.push({
            url: stripURLSecrets(reqURL),
            method: route.request().method(),
          });
          return route.abort("blockedbyclient");
        }
        return route.continue();
      });

      if (typeof context.routeWebSocket === "function") {
        await context.routeWebSocket(/.*/, (ws) => {
          if (!isWebSocketOriginAllowed(ws.url(), allowedOrigins)) {
            diagnostics.blocked_requests.push({
              url: stripURLSecrets(ws.url()),
              method: "WEBSOCKET",
            });
            ws.close({ code: 1008, reason: "origin not allowed" });
            return;
          }
          ws.connectToServer();
        });
      }

      page = await context.newPage();

      page.on("console", (msg) => {
        if (msg.type() === "error") {
          diagnostics.console_errors.push(msg.text());
        }
      });
      page.on("pageerror", (err) => {
        diagnostics.page_errors.push(String(err?.message || err));
      });
      page.on("response", (res) => {
        if (res.status() >= 500) {
          diagnostics.failed_requests.push({
            url: stripURLSecrets(res.url()),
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
        diagnostics.failed_requests.push({
          url: stripURLSecrets(req.url()),
          method: req.method(),
          failure,
        });
      });
    } catch (err) {
      console.error(`playwright replay infra error: browser setup failed: ${err?.message || err}`);
      exitCode = EXIT_INFRA;
      return;
    }

    // Flow execution phase: deterministic step/assertion failures exit EXIT_RED (1).
    try {
      if (flow.url) {
        const fullStart = resolveStepURL(flow.url, targetURL);
        if (!isOriginAllowed(fullStart, allowedOrigins)) {
          throw new Error(`flow url origin not allowed: ${stripURLSecrets(fullStart)}`);
        }
        await page.goto(fullStart, { waitUntil: "domcontentloaded", timeout: 15000 });
      }

      const steps = Array.isArray(flow.steps) ? flow.steps : [];
      for (let i = 0; i < steps.length; i++) {
        const step = steps[i];
        const timeout = Number(step.timeout_ms) > 0 ? Number(step.timeout_ms) : 5000;
        const label = `step[${i}] (${step.action})`;
        try {
          switch (step.action) {
            case "goto": {
              const full = resolveStepURL(step.url, targetURL);
              if (!isOriginAllowed(full, allowedOrigins)) {
                throw new Error(`origin not allowed: ${stripURLSecrets(full)}`);
              }
              await page.goto(full, { waitUntil: "domcontentloaded", timeout });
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
              const total = diagnostics.console_errors.length + diagnostics.page_errors.length;
              if (total > 0) {
                throw new Error(`observed ${total} console/page error(s): ${diagnostics.console_errors.concat(diagnostics.page_errors)[0]}`);
              }
              break;
            }
            case "expect_no_failed_requests": {
              if (diagnostics.failed_requests.length > 0) {
                const first = diagnostics.failed_requests[0];
                throw new Error(`observed ${diagnostics.failed_requests.length} failed request(s): ${first.method} ${first.url} (${first.status || first.failure})`);
              }
              break;
            }
            case "screenshot": {
              if (!verifyDir) {
                throw new Error("AGY_VERIFY_DIR is not set");
              }
              const dst = safeScreenshotPath(verifyDir, step.path);
              await page.screenshot({ path: dst, fullPage: true });
              break;
            }
            default:
              throw new Error(`unsupported action ${JSON.stringify(step.action)}`);
          }
        } catch (err) {
          throw new Error(`${label}: ${err.message}`);
        }
      }
      console.log(`playwright replay passed (${steps.length} step(s))`);
    } catch (err) {
      console.error(`playwright replay failed: ${err.message}`);
      exitCode = EXIT_RED;
    }
  } finally {
    if (page !== null) {
      writeDiagnostics(diagFile, diagnostics);
    }
    if (browser) {
      await browser.close().catch(() => {});
    }
    if (proxy?.server) {
      await new Promise((r) => proxy.server.close(r));
    }
  }

  process.exit(exitCode);
}

main().catch((err) => {
  console.error(`playwright replay infra error: ${err?.message || err}`);
  process.exit(EXIT_INFRA);
});
