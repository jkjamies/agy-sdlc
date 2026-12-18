// Embedded declarative Playwright replay runner for agy-sdlc.
// Executes pure-data .pw.json flows without evaluating arbitrary user/LLM JS.
// Exit codes:
//   0 = flow passed (Green)
//   1 = deterministic assertion/interaction failure (Red)
//   2 = harness/infrastructure error (missing playwright/chromium, bad env)

import fs from "node:fs";
import { createRequire } from "node:module";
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
  const base = path.resolve(verifyDir);
  const dst = path.resolve(base, ...parts);
  const check = path.relative(base, dst);
  if (!check || check.startsWith("..") || path.isAbsolute(check)) {
    throw new Error("screenshot path escapes verify directory");
  }
  fs.mkdirSync(path.dirname(dst), { recursive: true });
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
  const roots = [
    process.cwd(),
    path.resolve(path.dirname(process.execPath), "..", "lib", "node_modules"),
  ];
  for (const modName of ["playwright", "playwright-core"]) {
    try {
      const mod = await import(modName);
      if (mod?.chromium) {
        return mod;
      }
    } catch {
      // try explicit search roots below (needed when script runs from temp dir)
    }
    for (const root of roots) {
      try {
        const req = createRequire(path.join(root, "__agy_resolve__.cjs"));
        const resolved = req.resolve(modName);
        const mod = await import(pathToFileURL(resolved).href);
        if (mod?.chromium) {
          return mod;
        }
        if (mod?.default?.chromium) {
          return mod.default;
        }
      } catch {
        // try next search root
      }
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

  let browser;
  try {
    browser = await pw.chromium.launch({ headless: true });
  } catch (err) {
    console.error(`playwright replay infra error: launch headless chromium: ${err.message}`);
    process.exit(EXIT_INFRA);
  }

  let exitCode = EXIT_OK;
  try {
    const context = await browser.newContext({
      viewport: parseViewport(flow.viewport || `${viewport.width}x${viewport.height}`),
    });

    await context.route("**/*", async (route) => {
      const reqURL = route.request().url();
      if (!isOriginAllowed(reqURL, allowedOrigins)) {
        diagnostics.blocked_requests.push({
          url: stripURLSecrets(reqURL),
          method: route.request().method(),
        });
        return route.abort("blockedbyclient");
      }
      if (!reqURL.startsWith("http://") && !reqURL.startsWith("https://")) {
        return route.continue();
      }
      try {
        const response = await route.fetch({ maxRedirects: 0 });
        const status = response.status();
        if (status >= 300 && status < 400) {
          const loc = response.headers()["location"];
          if (loc) {
            let dest = "";
            try {
              dest = new URL(loc, reqURL).toString();
            } catch {
              dest = "";
            }
            if (!dest || !isOriginAllowed(dest, allowedOrigins)) {
              diagnostics.blocked_requests.push({
                url: stripURLSecrets(dest || loc),
                method: route.request().method(),
              });
              return route.abort("blockedbyclient");
            }
          }
        }
        return route.fulfill({ response });
      } catch {
        return route.abort("failed");
      }
    });

    const page = await context.newPage();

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
              const wantFull = wantRaw.startsWith("/") ? resolveStepURL(wantRaw, targetURL) : wantRaw;
              await pollUntil(async () => {
                const cur = page.url();
                if (cur !== wantFull && !cur.includes(wantRaw)) {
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
            const wantFull = wantRaw.startsWith("/") ? resolveStepURL(wantRaw, targetURL) : wantRaw;
            await pollUntil(async () => {
              const cur = page.url();
              if (cur !== wantFull && !cur.includes(wantRaw)) {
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
  } finally {
    writeDiagnostics(diagFile, diagnostics);
    await browser.close().catch(() => {});
  }

  process.exit(exitCode);
}

main().catch((err) => {
  console.error(`playwright replay infra error: ${err?.message || err}`);
  process.exit(EXIT_INFRA);
});
