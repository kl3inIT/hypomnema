// Drives the built app on a Windows runner through WebView2's DevTools protocol (Microsoft's documented way to
// automate WebView2 with Playwright): each tab and status of the Connection window, sign-in to the real control
// plane with its web client (web/tests/server behind tests/front.mjs) and to a stand-in second server
// (tests/fake-server.mjs), the session cookie and where it goes, the link policy, the GitHub App's registration and
// installation against a stand-in GitHub (tests/fake-github.mjs), closing to the tray and reopening signed in, and
// the Node the app carries: paired from the tray, restarted when killed, offline, stopped, giving up, and ended by
// Quit. It saves a screenshot of each state. Usage:
//   node smoke.mjs <app.exe> <server.pfx> <pfx passphrase> <screenshots dir> <playwright-core dir> \
//     <control plane exe> <web dir>
import { execFileSync, spawn } from "node:child_process";
import { copyFileSync, createReadStream, mkdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { createServer as createHttpsServer } from "node:https";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const [exe, pfx, passphrase, shots, playwrightDir, controlPlane, webDir, v2Installer, v2Sig, pubkeyFile] =
  process.argv.slice(2);
const { chromium } = await import(pathToFileURL(join(playwrightDir, "node_modules/playwright-core/index.mjs")));
const here = dirname(fileURLToPath(import.meta.url));
const port = 9222;
const LAB = "https://localhost:8443";
const SECOND = "https://localhost:8444";
// web/tests/server's address and its owner's password.
const CONTROL_PLANE = "http://127.0.0.1:4180";
const LAB_PASSWORD = "browser tests";
const GITHUB_PORT = 8445;
const GITHUB_PROXY = "http://127.0.0.1:8446";
const CONNECTION_PAGE = "http://tauri.localhost/index.html#connection";
// Where the app keeps its Node (apps/windows/src-tauri/src/node.rs, home) and WebView2 profile.
const NODE_HOME = join(process.env.LOCALAPPDATA, "Hypomnema", "Node");
const WEBVIEW_DATA = join(process.env.LOCALAPPDATA, "dev.hypomnema.windows", "EBWebView");
mkdirSync(shots, { recursive: true });

function check(ok, what) {
  if (!ok) throw new Error(`failed: ${what}`);
  console.log(`ok: ${what}`);
}

// -EncodedCommand keeps a script's quotes intact through Windows' command-line quoting.
const powershell = (script) =>
  execFileSync("powershell", [
    "-NoProfile",
    "-EncodedCommand",
    Buffer.from(`$ProgressPreference = 'SilentlyContinue'; ${script}`, "utf16le").toString("base64"),
  ]).toString();

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Each stand-in's output lines, by its label, so a step can check what reached it.
const logs = new Map();

async function startNode(label, script, ...args) {
  const child = spawn(process.execPath, [join(here, script), pfx, passphrase, ...args], {
    stdio: ["ignore", "pipe", "inherit"],
  });
  const lines = logs.get(label) ?? [];
  logs.set(label, lines);
  child.stdout.on("data", (chunk) => {
    process.stdout.write(`[${label}] ${chunk}`);
    lines.push(...String(chunk).split("\n").filter(Boolean));
  });
  await new Promise((resolve) => child.stdout.once("data", resolve));
  return child;
}

const startServer = (origin) => startNode(new URL(origin).port, "fake-server.mjs", new URL(origin).port);

// The control plane reaches GitHub only through the stand-in's proxy, which refuses every other host.
async function startControlPlane() {
  const child = spawn(controlPlane, [], {
    cwd: webDir,
    stdio: ["ignore", "pipe", "pipe"],
    env: { ...process.env, HYPOMNEMA_PUBLIC_URL: LAB, HTTPS_PROXY: GITHUB_PROXY, HTTP_PROXY: GITHUB_PROXY },
  });
  child.stdout.on("data", (chunk) => process.stdout.write(`[control plane] ${chunk}`));
  child.stderr.on("data", (chunk) => process.stdout.write(`[control plane] ${chunk}`));
  for (let i = 0; i < 240; i++) {
    if (child.exitCode !== null) throw new Error(`the control plane exited with ${child.exitCode}`);
    try {
      if ((await fetch(`${CONTROL_PLANE}/api/v1/me`)).status === 401) return child;
    } catch {
      // Not listening yet.
    }
    await sleep(500);
  }
  throw new Error("the control plane did not come up");
}

async function stopProcess(child) {
  if (child.exitCode === null) {
    child.kill();
    await new Promise((resolve) => child.once("exit", resolve));
  }
  await sleep(1000);
}

function snapshotProcesses() {
  const dir = WEBVIEW_DATA.replaceAll("'", "''");
  const raw = powershell(
    `$dir = '${dir}'; ` +
      "@(Get-CimInstance Win32_Process | ForEach-Object { " +
      "[PSCustomObject]@{ " +
      "pid = [int]$_.ProcessId; " +
      "ppid = [int]$_.ParentProcessId; " +
      "name = [string]$_.Name; " +
      "profile = ($null -ne $_.CommandLine -and $_.CommandLine.IndexOf($dir, [StringComparison]::OrdinalIgnoreCase) -ge 0); " +
      "created = if ($_.CreationDate) { $_.CreationDate.Ticks.ToString() } else { '' } " +
      "} }) | ConvertTo-Json -Compress",
  ).trim();
  if (!raw) return [];
  const parsed = JSON.parse(raw);
  return Array.isArray(parsed) ? parsed : [parsed];
}

const OWNED_DIRECT_CHILDREN = new Set(["msedgewebview2.exe", "hypomnema-node.exe"]);

function collectAppTree(procs, rootPid, prevTree) {
  const tree = new Map();
  for (const proc of procs) {
    const known = prevTree?.get(proc.pid);
    if (
      (prevTree === null && proc.pid === rootPid) ||
      (known && known.created === proc.created) ||
      proc.profile ||
      proc.name.toLowerCase() === "hypomnema-node.exe"
    ) {
      tree.set(proc.pid, proc);
    }
  }
  // Walk descendants of tracked processes (including ones alive in the previous poll, so a grandchild whose parent
  // exited between polls stays tracked). Direct children of rootPid are filtered to owned runtime processes so an
  // external browser launched via ShellExecute (e.g. msedge.exe from the link-policy test) is not waited on.
  let added = true;
  while (added) {
    added = false;
    for (const proc of procs) {
      if (tree.has(proc.pid)) continue;
      if (proc.ppid === rootPid) {
        if (OWNED_DIRECT_CHILDREN.has(proc.name.toLowerCase())) {
          tree.set(proc.pid, proc);
          added = true;
        }
        continue;
      }
      if (tree.has(proc.ppid) || prevTree?.has(proc.ppid)) {
        tree.set(proc.pid, proc);
        added = true;
      }
    }
  }
  return tree;
}

async function waitForAppTreeExit(rootPid, initialTree, timeout = 30_000) {
  let tree = initialTree;
  const deadline = Date.now() + timeout;
  for (;;) {
    tree = collectAppTree(snapshotProcesses(), rootPid, tree);
    if (tree.size === 0) {
      console.log("ok: app process tree exited");
      return;
    }
    if (Date.now() > deadline) {
      const remaining = [...tree.values()].map((p) => `${p.name} (pid ${p.pid}, ppid ${p.ppid})`).join(", ");
      throw new Error(`failed: app process tree did not exit within ${timeout}ms: ${remaining}`);
    }
    await sleep(250);
  }
}

// Stops the app and waits for its entire process tree (WebView2 children and the Node, if running) to exit before
// touching its profile directory.
async function stopApp(child, timeout = 30_000) {
  const initialTree = collectAppTree(snapshotProcesses(), child.pid, null);
  if (child.exitCode === null) {
    child.kill();
    await new Promise((resolve) => child.once("exit", resolve));
  }
  await waitForAppTreeExit(child.pid, initialTree, timeout);
}

let updateServer = null;
let updaterEnv = {};
if (v2Installer && v2Sig && pubkeyFile) {
  const signature = readFileSync(v2Sig, "utf8").trim();
  const pubkey = readFileSync(pubkeyFile, "utf8").trim();
  const installerSize = statSync(v2Installer).size;
  const installerName = "Hypomnema_0.2.0_x64-setup.exe";
  updateServer = createHttpsServer({ pfx: readFileSync(pfx), passphrase }, (req, res) => {
    const url = new URL(req.url, "https://localhost");
    const serverPort = updateServer.address().port;
    console.log(`[updater] ${req.method} ${url.pathname}`);
    if (url.pathname === "/latest.json") {
      const body = JSON.stringify({
        version: "0.2.0",
        notes: "Hypomnema 0.2.0 test update",
        pub_date: "2026-12-08T00:00:00Z",
        platforms: {
          "windows-x86_64": {
            signature,
            url: `https://localhost:${serverPort}/${installerName}`,
          },
        },
      });
      res.writeHead(200, { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(body) });
      res.end(body);
      return;
    }
    if (url.pathname === `/${installerName}`) {
      res.writeHead(200, { "Content-Type": "application/octet-stream", "Content-Length": installerSize });
      // Throttle across ~15 chunks over ~3s so the downloading progress bar is reliably captured.
      const chunkSize = Math.max(65536, Math.ceil(installerSize / 15));
      const stream = createReadStream(v2Installer, { highWaterMark: chunkSize });
      stream.on("data", (chunk) => {
        stream.pause();
        res.write(chunk);
        setTimeout(() => stream.resume(), 200);
      });
      stream.on("end", () => res.end());
      stream.on("error", () => res.destroy());
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise((resolve) => updateServer.listen(0, "127.0.0.1", resolve));
  updaterEnv = {
    HYPOMNEMA_UPDATER_ENDPOINT: `https://localhost:${updateServer.address().port}/latest.json`,
    HYPOMNEMA_UPDATER_PUBKEY: pubkey,
  };
  console.log(`ok: local HTTPS updater feed at ${updaterEnv.HYPOMNEMA_UPDATER_ENDPOINT}`);
}

function launch() {
  // CI opens WebView2's DevTools port with the machine's WebView2 policy key (ci.yml, Windows app).
  const app = spawn(exe, [], {
    stdio: "inherit",
    env: { ...process.env, ...updaterEnv },
  });
  app.on("exit", (code) => console.log(`app exited with ${code}`));
  return app;
}

async function attach() {
  let last;
  for (let i = 0; i < 120; i++) {
    try {
      const version = await (await fetch(`http://127.0.0.1:${port}/json/version`)).json();
      const browser = await chromium.connectOverCDP(`http://127.0.0.1:${port}`);
      console.log(`attached to ${version.Browser}`);
      for (let j = 0; j < 60; j++) {
        const page = browser.contexts().flatMap((context) => context.pages())[0];
        if (page) return { browser, page };
        await sleep(500);
      }
    } catch (error) {
      last = error;
      if (i % 20 === 0) console.log(`waiting for WebView2's DevTools endpoint: ${error.message}`);
      await sleep(500);
    }
  }
  throw new Error(`WebView2's DevTools endpoint did not come up: ${last?.message}`);
}

function desktopShot(name) {
  const path = join(shots, `${name}.png`).replaceAll("'", "''");
  powershell(
    "Add-Type -AssemblyName System.Windows.Forms, System.Drawing; " +
      "$b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds; $i = New-Object System.Drawing.Bitmap $b.Width, $b.Height; " +
      "[System.Drawing.Graphics]::FromImage($i).CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size); " +
      `$i.Save('${path}')`,
  );
}

const user32 =
  "Add-Type -Name W -Namespace U -MemberDefinition '" +
  '[DllImport("user32.dll", CharSet = CharSet.Unicode)] public static extern IntPtr FindWindow(string c, string t);' +
  '[DllImport("user32.dll")] public static extern bool IsWindow(IntPtr h);' +
  '[DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);' +
  '[DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr h, uint m, IntPtr w, IntPtr l);' +
  '[DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);' +
  '[DllImport("user32.dll")] public static extern void mouse_event(uint f, int x, int y, uint d, System.UIntPtr e);' +
  "'; ";

// Right-clicks the app's tray icon through UI Automation, opening the hidden-icons flyout first when the
// taskbar keeps it there.
const OPEN_TRAY_MENU = `
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
${user32}
$A = [Windows.Automation.AutomationElement]
function Find($type, $pattern) {
  $found = $A::RootElement.FindAll([Windows.Automation.TreeScope]::Descendants,
    (New-Object Windows.Automation.PropertyCondition($A::ControlTypeProperty, $type)))
  foreach ($b in $found) { if ($b.Current.Name -match $pattern) { return $b } }
}
function Click($element, $down, $up) {
  $r = $element.Current.BoundingRectangle
  [void][U.W]::SetCursorPos([int]($r.X + $r.Width / 2), [int]($r.Y + $r.Height / 2))
  [U.W]::mouse_event($down, 0, 0, 0, [System.UIntPtr]::Zero)
  [U.W]::mouse_event($up, 0, 0, 0, [System.UIntPtr]::Zero)
}
$Button = [Windows.Automation.ControlType]::Button
$icon = Find $Button '^Hypomnema($| )'
if (-not $icon) {
  $chevron = Find $Button '(?i)show hidden icons'
  if (-not $chevron) { throw 'no tray icon and no hidden-icons button' }
  $chevron.GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
  Start-Sleep -Milliseconds 800
  $icon = Find $Button '^Hypomnema($| )'
}
if (-not $icon) { throw 'the tray icon is not found' }
Click $icon 0x0008 0x0010
Start-Sleep -Milliseconds 800
`;

const closeMenus = () =>
  powershell("Add-Type -AssemblyName System.Windows.Forms; [System.Windows.Forms.SendKeys]::SendWait('{ESC}{ESC}')");

// Photographs the tray menu.
function trayMenuShot(name) {
  powershell(OPEN_TRAY_MENU);
  desktopShot(name);
  closeMenus();
}

// Chooses an item of the tray menu by its access key, the first letter of its title (tray.rs, access_key).
// Runs in a single PowerShell process and verifies the Win32 popup menu (#32768) opens before sending the key
// and closes after, avoiding focus loss from spawning a second PowerShell process or a concurrent tray rebuild.
function trayClick(title) {
  const key = title[0].toLowerCase();
  const script = `
Add-Type -AssemblyName System.Windows.Forms, UIAutomationClient, UIAutomationTypes
${user32}
$A = [Windows.Automation.AutomationElement]
function Find($type, $pattern) {
  $found = $A::RootElement.FindAll([Windows.Automation.TreeScope]::Descendants,
    (New-Object Windows.Automation.PropertyCondition($A::ControlTypeProperty, $type)))
  foreach ($b in $found) { if ($b.Current.Name -match $pattern) { return $b } }
}
function Click($element, $down, $up) {
  $r = $element.Current.BoundingRectangle
  [void][U.W]::SetCursorPos([int]($r.X + $r.Width / 2), [int]($r.Y + $r.Height / 2))
  [U.W]::mouse_event($down, 0, 0, 0, [System.UIntPtr]::Zero)
  [U.W]::mouse_event($up, 0, 0, 0, [System.UIntPtr]::Zero)
}
function PopupOpen { [U.W]::FindWindow('#32768', [NullString]::Value) -ne [IntPtr]::Zero }
function WaitPopup($wanted, $ms) {
  $deadline = (Get-Date).AddMilliseconds($ms)
  while ((Get-Date) -lt $deadline) {
    if ((PopupOpen) -eq $wanted) { return $true }
    Start-Sleep -Milliseconds 50
  }
  return ((PopupOpen) -eq $wanted)
}
$Button = [Windows.Automation.ControlType]::Button
for ($attempt = 1; $attempt -le 3; $attempt++) {
  $icon = Find $Button '^Hypomnema($| )'
  if (-not $icon) {
    $chevron = Find $Button '(?i)show hidden icons'
    if (-not $chevron) { throw 'no tray icon and no hidden-icons button' }
    $chevron.GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
    Start-Sleep -Milliseconds 800
    $icon = Find $Button '^Hypomnema($| )'
  }
  if (-not $icon) { throw 'the tray icon is not found' }
  Click $icon 0x0008 0x0010
  if (WaitPopup $true 2000) {
    Start-Sleep -Milliseconds 100
    [System.Windows.Forms.SendKeys]::SendWait('${key}')
    if (WaitPopup $false 1500) { exit 0 }
    [System.Windows.Forms.SendKeys]::SendWait('{ESC}{ESC}')
    [void](WaitPopup $false 500)
  }
  Start-Sleep -Milliseconds 300
}
throw 'the tray menu did not accept access key ${key}'
`;
  powershell(script);
  console.log(`ok: chose "${title}" in the tray menu`);
}

// WM_CLOSE (0x10), what the title bar's close button sends: the window hides and the app stays in the tray.
async function closeMainWindow() {
  // PowerShell passes $null to a string parameter as "", which FindWindow would take as a class name.
  const handle = powershell(`${user32}[U.W]::FindWindow([NullString]::Value, 'Hypomnema')`).trim();
  check(/^[1-9]\d*$/.test(handle), `the main window is found (${handle})`);
  powershell(`${user32}[void][U.W]::SendMessage([IntPtr]${handle}, 0x10, [IntPtr]::Zero, [IntPtr]::Zero)`);
  await sleep(3000);
  const after = powershell(`${user32}"$([U.W]::IsWindow([IntPtr]${handle})) $([U.W]::IsWindowVisible([IntPtr]${handle}))"`);
  check(after.trim() === "True False", "the window is hidden, not destroyed");
}

const shot = (page, name) => page.screenshot({ path: join(shots, `${name}.png`) });
const onServer = (page, origin) =>
  page.waitForURL((url) => url.origin === new URL(origin).origin, { timeout: 30_000 });
const serverState = (page) => page.locator("#state").textContent();
// Signed in: the web client's message box on the control plane, the stand-in's own word on the second server.
async function signedInTo(page, origin) {
  if (origin === LAB) {
    await page.getByRole("textbox", { name: "Message" }).waitFor({ timeout: 60_000 });
    return true;
  }
  await page.locator("#state").waitFor();
  return (await serverState(page)) === "signed in";
}
const statusIs = (page, kind) => page.locator(`#status[data-kind="${kind}"]`).waitFor({ timeout: 30_000 });

async function connectionWindow(page) {
  // What the tray's Connection… does.
  await page.evaluate((url) => (location.href = url), CONNECTION_PAGE);
  await page.waitForURL((url) => url.hostname === "tauri.localhost");
  await page.locator("#status:not([data-kind=loading])").waitFor();
}

async function signIn(page, server, name) {
  await page.fill("#server", server);
  await page.fill("#name", name);
  await page.fill("#username", "owner");
  await page.fill("#password", server === LAB ? LAB_PASSWORD : "correct horse");
  await page.click("#submit");
  await onServer(page, server);
  check(await signedInTo(page, server), `${name} opens signed in`);
}

const github = await startNode("github", "fake-github.mjs", String(GITHUB_PORT), new URL(GITHUB_PROXY).port);
const controlPlaneProcess = await startControlPlane();
let lab = await startNode("8443", "front.mjs", new URL(LAB).port, new URL(CONTROL_PLANE).port);
let second = await startServer(SECOND);

// 1. First start: the bundled Connection window, no server yet.
let app = launch();
let { browser, page } = await attach();
await page.waitForURL((url) => url.hostname === "tauri.localhost");
check(true, `the Connection window is bundled (${page.url()})`);
await statusIs(page, "not_configured");
check(true, "status: no server yet");
await shot(page, "01-connection-empty");

// 2. Test: a public plain-http address is refused; a bare host name means https; the stand-in answers as Hypomnema.
await page.fill("#server", "http://hypomnema.example.com");
await page.click("#test");
await page.locator("#result", { hasText: "https://" }).waitFor();
check(true, "Test refuses public plain http");
await page.fill("#server", "localhost:8443");
await page.click("#test");
await page.locator('#result[data-kind="signed_out"]').waitFor();
check(true, "Test of a bare host name reaches https://localhost:8443 as a Hypomnema server");
await shot(page, "02-connection-test-reachable");

// 3. The form filled in, then a wrong password refused with a reason.
await page.fill("#name", "Lab");
await page.fill("#username", "owner");
await page.fill("#password", "x");
await shot(page, "03-connection-filled");
await page.click("#submit");
await page.locator("#result", { hasText: "Wrong name or password" }).waitFor();
check(true, "a wrong password is refused");
await shot(page, "04-connection-error-wrong-password");

// 4. Sign in: the control plane's web client opens in the window, carrying the session cookie.
await signIn(page, LAB, "Lab");
await shot(page, "05-web-client-signed-in");
desktopShot("05-desktop");
const cookies = (await page.context().cookies(LAB)).filter((cookie) => cookie.name.includes("hypomnema_session"));
console.log(JSON.stringify(cookies.map(({ value, ...rest }) => rest)));
check(cookies.length === 1, "one session cookie");
const [cookie] = cookies;
check(cookie.name === "__Host-hypomnema_session", "the secure cookie name is kept");
check(cookie.domain === "localhost", `host-only for ${cookie.domain}, no leading dot`);
check(cookie.httpOnly && cookie.secure && cookie.sameSite === "Lax", "HttpOnly, Secure, SameSite=Lax");
check((await page.context().cookies("https://example.com/")).length === 0, "no cookie for another origin");

// 5. The cookie goes to the server's origin alone, not to another port of its host: neither with a request from a
// page (the web client's own policy lifted, as a page of the host without one would send it) nor in a sign-in
// window that an identity provider on that port would open with the control plane's MCP callback.
const cdp = await page.context().newCDPSession(page);
await cdp.send("Page.setBypassCSP", { enabled: true });
await page.reload();
await signedInTo(page, LAB);
await page.evaluate(async (url) => {
  await fetch(url, { mode: "no-cors", credentials: "include" }).catch(() => {});
}, `${SECOND}/probe`);
await cdp.send("Page.setBypassCSP", { enabled: false });
await cdp.detach();
await page.reload();
await signedInTo(page, LAB);
const callback = `${LAB}/api/v1/integrations/mcp/oauth/callback`;
await page.evaluate(
  (url) => window.open(url, "_blank"),
  `${SECOND}/authorize?client_id=smoke&redirect_uri=${encodeURIComponent(callback)}`,
);
await sleep(5000);
const leaked = logs.get("8444").filter((line) => /\/(probe|authorize) .*\(cookie\)/.test(line));
check(leaked.length === 0, `no request to ${SECOND} carries the session cookie${leaked.length ? `: ${leaked}` : ""}`);
const windows = browser.contexts().flatMap((context) => context.pages());
check(!windows.some((one) => one.url().startsWith(SECOND)), "no app window loads another port of the host");

// 6. An external address stays out of the window (the app hands it to the default browser).
await page.evaluate(() => (location.href = "https://example.com/"));
await sleep(3000);
check(new URL(page.url()).origin === LAB, "an external address does not leave the server");

// 7. The GitHub App: registered from its manifest and installed on GitHub's pages in the window, each return to
// the control plane carrying the session, until its own page says the installation was read.
await page.evaluate((url) => (location.href = url), `${LAB}/api/v1/integrations/github/app/setup`);
await page.locator("button", { hasText: "Create GitHub App" }).waitFor();
await shot(page, "06-github-app-setup");
await page.locator("button", { hasText: "Create GitHub App" }).click();
await page.waitForURL((url) => url.hostname === "github.com", { timeout: 30_000 });
await page.locator("#create").waitFor();
check(true, `GitHub's registration opens in the window (${page.url()})`);
await shot(page, "07-github-create-app");
await page.click("#create");
await onServer(page, LAB);
await page.locator(".note", { hasText: "The App is registered" }).waitFor();
check(true, "the control plane registered the App from GitHub's code");
await shot(page, "08-github-app-registered");
await page.locator("a", { hasText: "Install it on repositories" }).click();
await page.waitForURL((url) => url.hostname === "github.com", { timeout: 30_000 });
await page.locator("#install").waitFor();
check(true, `GitHub's installation opens in the window (${page.url()})`);
await shot(page, "09-github-app-install");
await page.click("#install");
await onServer(page, LAB);
await page.locator(".note", { hasText: "installations were read again" }).waitFor();
check(
  (await page.locator("table").textContent()).includes("owner-login/hypomnema"),
  "the control plane's page lists the installation",
);
await shot(page, "10-github-app-installed");
await page.evaluate(() => (location.href = "https://github.com/"));
await sleep(3000);
check(new URL(page.url()).origin === LAB, "after the return, github.com is external again");

// 8. Connection…: connected.
await connectionWindow(page);
await statusIs(page, "connected");
check((await page.locator("#status-detail").textContent()).includes("Lab"), "status: connected to Lab");
await shot(page, "11-connection-connected");

// 9. Servers: add a second server, then the saved list.
await page.click("#tab-servers");
await page.click("#add");
await signIn(page, SECOND, "Second");
await connectionWindow(page);
await page.click("#tab-servers");
await page.locator("#server-list li").nth(1).waitFor();
check((await page.locator("#server-list li").count()) === 2, "two saved servers");
await shot(page, "12-servers-two-saved");

// 10. About: the logo and the version.
await page.click("#tab-about");
check((await page.locator("#version").textContent()) === "Version 0.1.0", "About shows the version");
check(await page.locator("#about img").evaluate((img) => img.naturalWidth > 0), "About shows the logo");
await shot(page, "13-about");

// 11. Sign out: signed out.
await page.click("#tab-connection");
await statusIs(page, "connected");
await page.click("#sign-out");
await statusIs(page, "signed_out");
check(true, "status: signed out");
await shot(page, "14-connection-signed-out");

// 12. Unreachable: the server is down.
await signIn(page, SECOND, "Second");
await connectionWindow(page);
await stopProcess(second);
await page.reload();
await statusIs(page, "unreachable");
check(true, "status: unreachable");
await shot(page, "15-connection-unreachable");

// 13. Session expired: the server is back and no longer knows the session.
second = await startServer(SECOND);
await page.click("#status-action");
await statusIs(page, "expired");
check(true, "status: session expired");
await shot(page, "16-connection-expired");

// 14. Remove a server, then switch to the other one from the list.
await page.click("#tab-servers");
await page.locator('#server-list li[data-origin="https://localhost:8444"] button.danger').click();
await shot(page, "17-servers-remove-confirm");
await page.locator("#server-list .confirm button.danger").click();
await page.locator('#server-list li[data-origin="https://localhost:8444"]').waitFor({ state: "detached" });
check((await page.locator("#server-list li").count()) === 1, "the removed server is gone");
await page.locator('#server-list li[data-origin="https://localhost:8443"] button.secondary').click();
await onServer(page, LAB);
check(await signedInTo(page, LAB), "Open in the list switches to Lab, signed in");

// 15. Closing the window keeps the app running in the tray.
await browser.close();
await closeMainWindow();
check(app.exitCode === null, "closing the window keeps the app running");
// Taskbar automation differs between Windows images, so a missing picture is reported, not failed.
try {
  trayMenuShot("18-tray-menu");
  console.log("ok: the tray menu photographed");
} catch (error) {
  console.log(`warning: no tray menu picture: ${error.message}`);
}

// 16. Quit and reopen with WebView2's own data removed: the session comes from the credential store alone.
await stopApp(app);
// Retry briefly only for transient locks outside our process tree (e.g. Windows Defender scanning closed profile
// files); our own WebView2 and Node processes have already exited above.
rmSync(WEBVIEW_DATA, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
app = launch();
({ browser, page } = await attach());
await onServer(page, LAB);
check(await signedInTo(page, LAB), "reopened signed in to Lab from the credential store");
await shot(page, "19-reopened-signed-in");

// 17. The Node the app carries (issue #2365), as the Mac app's (#2363): not paired yet.
const readStatus = () => {
  try {
    return JSON.parse(readFileSync(join(NODE_HOME, "app-status.json"), "utf8"));
  } catch {
    return null;
  }
};
const alive = (pid) => {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
};
async function waitFor(what, probe, timeout = 90_000) {
  const deadline = Date.now() + timeout;
  for (;;) {
    const found = probe();
    if (found) {
      check(true, what);
      return found;
    }
    if (Date.now() > deadline) throw new Error(`failed: ${what}`);
    await sleep(500);
  }
}
const nodeProcesses = () =>
  powershell("@(Get-Process -Name hypomnema-node -ErrorAction SilentlyContinue).Count").trim();

check(readStatus() === null, "no Node before pairing");
trayMenuShot("20-node-not-paired");

// 18. Pair this computer from the tray: no token on screen; the Node connects and is listed as taking only the work
// that names it.
trayClick("Pair this computer…");
let status = await waitFor("the paired Node connects", () => (readStatus()?.connected ? readStatus() : null), 180_000);
const config = JSON.parse(readFileSync(join(NODE_HOME, "config.json"), "utf8"));
check(config.app === true && config.url === LAB, "the Node is configured for the app, for Lab");
const nodes = await page.evaluate(async () => (await (await fetch("/api/v1/nodes")).json()).data);
console.log(JSON.stringify(nodes.map(({ name, named_only, connected, os }) => ({ name, named_only, connected, os }))));
check(nodes.length === 1 && nodes[0].named_only === true, "the control plane lists one node, named work only");
trayMenuShot("21-node-connected");
await page.evaluate((url) => (location.href = url), `${LAB}/settings/machines`);
await page.getByText("Named work only").first().waitFor({ timeout: 60_000 });
await shot(page, "22-machines-named-work-only");

// 19. Closing the window keeps the Node running.
await browser.close();
await closeMainWindow();
check(alive(status.pid), "the Node runs with the window closed");
trayMenuShot("23-node-running-window-closed");

// 20. A Node that ends by itself is started again.
process.kill(status.pid);
const killed = status.pid;
status = await waitFor(
  "the app starts the killed Node again",
  () => {
    const now = readStatus();
    return now && now.pid !== killed && now.connected ? now : null;
  },
  120_000,
);

// 21. Offline: the control plane cannot be reached; the Node says why and reconnects.
await stopProcess(lab);
await waitFor("the Node says it is offline", () => readStatus()?.connected === false && readStatus()?.error);
trayMenuShot("24-node-reconnecting");
lab = await startNode("8443", "front.mjs", new URL(LAB).port, new URL(CONTROL_PLANE).port);
status = await waitFor("the Node reconnects", () => (readStatus()?.connected ? readStatus() : null));
// Let follow_node's 500ms ticker finish rebuilding the tray menu before opening it.
await sleep(1000);

// 22. Stop: the Node ends and stays stopped.
trayClick("Stop the Node");
await waitFor("Stop ends the Node", () => !alive(status.pid));
trayMenuShot("25-node-stopped");

// 23. A Node that cannot run is started again with a growing delay, then left with why: its configuration broken
// for the test, it ends at once each time (1, 2, 4 and 8 seconds between the first five starts, then it gives up).
const configPath = join(NODE_HOME, "config.json");
copyFileSync(configPath, `${configPath}.smoke`);
writeFileSync(configPath, "{");
trayClick("Start the Node");
await sleep(9_000);
trayMenuShot("26-node-restarting");
await sleep(30_000);
trayMenuShot("27-node-error");
copyFileSync(`${configPath}.smoke`, configPath);
rmSync(`${configPath}.smoke`);
const before = readStatus()?.pid;
trayClick("Start the Node");
status = await waitFor("Start runs the Node again", () => {
  const now = readStatus();
  return now && now.pid !== before && now.connected ? now : null;
});

// 24. Quit ends the app and its Node.
const quitTree = collectAppTree(snapshotProcesses(), app.pid, null);
trayClick("Quit Hypomnema");
await waitFor("Quit ends the app", () => app.exitCode !== null, 30_000);
await waitFor("Quit ends the Node", () => nodeProcesses() === "0", 30_000);
await waitForAppTreeExit(app.pid, quitTree);

// 25. In-app update (Tauri updater plugin): build N (0.1.0) updates from local latest.json to N+1 (0.2.0) and
// reopens on 0.2.0 (issue #2366).
if (updateServer) {
  app = launch();
  ({ browser, page } = await attach());
  await onServer(page, LAB);
  await connectionWindow(page);
  await page.click("#tab-about");
  check((await page.locator("#version").textContent()) === "Version 0.1.0", "before update: Version 0.1.0");

  await page.click("#check-updates");
  await page.locator('#update-status[data-kind="available"]').waitFor({ timeout: 30_000 });
  check(
    (await page.locator("#update-status").textContent()) === "Hypomnema 0.2.0 is available. You have 0.1.0.",
    "updater reports 0.2.0 available",
  );
  await shot(page, "28-win-update-available");
  try {
    trayMenuShot("28-win-tray-update-available");
  } catch (error) {
    console.log(`warning: no tray menu picture for available: ${error.message}`);
  }

  await page.click("#install-update");
  await page.locator('#update-status[data-kind="downloading"]').waitFor({ timeout: 20_000 });
  await sleep(700);
  await shot(page, "29-win-update-downloading");

  await page.locator('#update-status[data-kind="ready_to_install"]').waitFor({ timeout: 60_000 });
  check(
    (await page.locator("#update-status").textContent()) === "Hypomnema 0.2.0 is ready to install.",
    "updater finished downloading and verifying signature",
  );
  await shot(page, "30-win-update-ready-to-install");
  try {
    trayMenuShot("30-win-tray-ready-to-install");
  } catch (error) {
    console.log(`warning: no tray menu picture for ready_to_install: ${error.message}`);
  }

  // Quit, install and reopen on 0.2.0.
  await page.click("#install-update");
  await browser.close();
  if (app.exitCode === null) {
    await new Promise((resolve) => app.once("exit", resolve));
  }
  console.log("ok: build N exited for NSIS install; waiting for 0.2.0 to reopen");
  await sleep(4000);
  ({ browser, page } = await attach());
  // The reopened app opens its saved server first; leave the connection page alone until that has settled.
  await onServer(page, LAB);
  await connectionWindow(page);
  await page.click("#tab-about");
  check((await page.locator("#version").textContent()) === "Version 0.2.0", "reopened on Version 0.2.0");
  await shot(page, "31-win-reopened-new-version");
  await browser.close();
  powershell("Get-Process -Name hypomnema-desktop -ErrorAction SilentlyContinue | Stop-Process -Force");
}
await stopProcess(lab);
await stopProcess(second);
await stopProcess(controlPlaneProcess);
await stopProcess(github);
if (updateServer) updateServer.close();
console.log("smoke passed");
