"use strict";

const invoke = window.__TAURI__.core.invoke;
const $ = (id) => document.getElementById(id);

// Status icons, by kind (outline icons drawn on a 24-unit grid).
const ICONS = {
  connected: '<circle cx="12" cy="12" r="9"/><path d="m8 12.5 2.7 2.7L16 9.8"/>',
  signed_out: '<circle cx="12" cy="8" r="4"/><path d="M4 20c1.5-3.5 4.4-5 8-5s6.5 1.5 8 5"/>',
  expired: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  unreachable: '<path d="M12 3 2 20h20L12 3z"/><path d="M12 10v4M12 17h.01"/>',
  not_configured: '<circle cx="12" cy="12" r="9"/><path d="M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .9-1 1.6v.6M12 17h.01"/>',
  loading: '<circle cx="12" cy="12" r="9" stroke-dasharray="4 4"/>',
};

let state = null;

function icon(kind) {
  return `<svg viewBox="0 0 24 24">${ICONS[kind] ?? ICONS.loading}</svg>`;
}

const TABS = ["connection", "servers", "about"];

function selectTab(name) {
  for (const tab of TABS) {
    $(`tab-${tab}`).setAttribute("aria-selected", String(tab === name));
    $(tab).hidden = tab !== name;
  }
  if (location.hash !== `#${name}`) {
    history.replaceState(null, "", `#${name}`);
  }
}

function selectTabFromHash() {
  const hash = location.hash.slice(1);
  if (TABS.includes(hash)) {
    selectTab(hash);
  }
}

function describe(status, server) {
  const name = server ? server.name : "";
  switch (status.kind) {
    case "connected":
      return ["Connected", `${name} · ${server.origin}`, "Open"];
    case "signed_out":
      return ["Signed out", `Sign in to ${name}.`, null];
    case "expired":
      return ["Session expired", `${name} no longer knows this sign-in. Sign in again.`, null];
    case "unreachable":
      return ["Unreachable", status.detail, "Try again"];
    case "not_configured":
      return ["No server yet", "Enter your Hypomnema server's address and sign in.", null];
    default:
      return ["Checking…", "", null];
  }
}

function showStatus(status, server) {
  const [title, detail, action] = describe(status, server);
  $("status").dataset.kind = status.kind;
  $("status").querySelector(".status-icon").innerHTML = icon(status.kind);
  $("status-title").textContent = title;
  $("status-detail").textContent = detail;
  $("status-action").textContent = action ?? "";
  $("status-action").hidden = !action;
  $("sign-out").hidden = !["connected", "expired"].includes(status.kind);
}

function showResult(status, problem) {
  const result = $("result");
  result.hidden = false;
  if (problem) {
    result.dataset.kind = "unreachable";
    result.innerHTML = icon("unreachable");
    result.append(problem);
    return;
  }
  const texts = {
    connected: "Reachable, and the saved session works.",
    signed_out: "Reachable: a Hypomnema server. Sign in to save it.",
    expired: "Reachable, but the saved session has ended. Sign in again.",
    unreachable: status.detail,
  };
  result.dataset.kind = status.kind;
  result.innerHTML = icon(status.kind);
  result.append(texts[status.kind] ?? "");
}

function renderServers() {
  const list = $("server-list");
  list.replaceChildren();
  $("no-servers").hidden = state.servers.length > 0;
  for (const server of state.servers) {
    const item = document.createElement("li");
    item.dataset.origin = server.origin;
    const text = document.createElement("div");
    const name = document.createElement("strong");
    name.textContent = server.name;
    const origin = document.createElement("span");
    origin.textContent = server.origin;
    text.append(name, origin);
    const badges = document.createElement("div");
    badges.className = "badges";
    if (server.current) badges.append(badge("Current", "current"));
    badges.append(badge(server.signed_in ? "Signed in" : "Signed out", server.signed_in ? "in" : "out"));
    const buttons = document.createElement("div");
    buttons.className = "row-actions";
    const open = button("Open", "secondary", () => openServer(server.origin));
    const remove = button("Remove", "danger", () => confirmRemove(item, server));
    buttons.append(open, remove);
    item.append(text, badges, buttons);
    list.append(item);
  }
}

function badge(text, kind) {
  const span = document.createElement("span");
  span.className = `badge ${kind}`;
  span.textContent = text;
  return span;
}

function button(text, kind, onClick) {
  const element = document.createElement("button");
  element.type = "button";
  element.className = kind;
  element.textContent = text;
  element.addEventListener("click", onClick);
  return element;
}

function confirmRemove(item, server) {
  const confirm = document.createElement("div");
  confirm.className = "confirm";
  const question = document.createElement("span");
  question.textContent = `Remove ${server.name} and its saved session?`;
  confirm.append(
    question,
    button("Cancel", "secondary", () => renderServers()),
    button("Remove", "danger", () => removeServer(server.origin)),
  );
  item.replaceChildren(confirm);
}

let updateKind = "idle";

function renderUpdate(outcome) {
  const status = $("update-status");
  const progress = $("update-progress");
  const checkBtn = $("check-updates");
  const installBtn = $("install-update");
  if (!outcome || outcome.kind === "idle") {
    updateKind = "idle";
    status.hidden = true;
    progress.hidden = true;
    checkBtn.hidden = false;
    checkBtn.disabled = false;
    checkBtn.textContent = "Check for updates";
    installBtn.hidden = true;
    return;
  }
  updateKind = outcome.kind;
  status.hidden = false;
  status.dataset.kind = outcome.kind;
  status.textContent = outcome.message ?? "";

  if (outcome.kind === "checking") {
    progress.hidden = true;
    checkBtn.hidden = false;
    checkBtn.disabled = true;
    checkBtn.textContent = "Checking…";
    installBtn.hidden = true;
  } else if (outcome.kind === "available") {
    progress.hidden = true;
    checkBtn.hidden = false;
    checkBtn.disabled = false;
    checkBtn.textContent = "Check for updates";
    installBtn.hidden = false;
    installBtn.disabled = false;
    installBtn.textContent = "Install";
  } else if (outcome.kind === "downloading") {
    progress.hidden = false;
    if (typeof outcome.percent === "number") {
      progress.value = outcome.percent;
    } else {
      progress.removeAttribute("value");
    }
    checkBtn.hidden = true;
    installBtn.hidden = true;
  } else if (outcome.kind === "ready_to_install") {
    progress.hidden = true;
    checkBtn.hidden = true;
    installBtn.hidden = false;
    installBtn.disabled = false;
    installBtn.textContent = "Install and restart";
  } else if (outcome.kind === "installing") {
    progress.hidden = true;
    checkBtn.hidden = true;
    installBtn.hidden = false;
    installBtn.disabled = true;
    installBtn.textContent = "Installing…";
  } else {
    progress.hidden = true;
    checkBtn.hidden = false;
    checkBtn.disabled = false;
    checkBtn.textContent = "Check for updates";
    installBtn.hidden = true;
  }
}

function render(next) {
  state = next;
  $("version").textContent = `Version ${state.version}`;
  showStatus(state.status, state.current);
  if (state.current && !$("server").value) {
    $("server").value = state.current.origin;
    $("name").value = state.current.name;
  }
  renderServers();
  renderUpdate(state.update);
}

async function load(command) {
  showStatus({ kind: "loading" });
  try {
    render(await invoke(command));
  } catch (problem) {
    showStatus({ kind: "unreachable", detail: String(problem) });
  }
}

async function openServer(origin) {
  const next = await invoke("open_server", { origin });
  if (next.opened) return;
  $("server").value = next.current.origin;
  $("name").value = next.current.name;
  render(next);
  selectTab("connection");
  $("username").focus();
}

async function removeServer(origin) {
  const next = await invoke("remove_server", { origin });
  if ($("server").value === origin) {
    $("server").value = "";
    $("name").value = "";
  }
  render(next);
}

$("tab-connection").addEventListener("click", () => selectTab("connection"));
$("tab-servers").addEventListener("click", () => selectTab("servers"));
$("tab-about").addEventListener("click", () => selectTab("about"));

$("status-action").addEventListener("click", () => {
  if (state?.status.kind === "connected") openServer(state.current.origin);
  else load("connection");
});

$("sign-out").addEventListener("click", async () => {
  render(await invoke("sign_out", { origin: state.current.origin }));
  $("username").focus();
});

$("add").addEventListener("click", () => {
  for (const id of ["server", "name", "username", "password"]) $(id).value = "";
  $("result").hidden = true;
  selectTab("connection");
  $("server").focus();
});

$("test").addEventListener("click", async () => {
  $("test").disabled = true;
  $("test").textContent = "Testing…";
  try {
    showResult(await invoke("test", { server: $("server").value }));
  } catch (problem) {
    showResult(null, String(problem));
  } finally {
    $("test").disabled = false;
    $("test").textContent = "Test";
  }
});

$("connect").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (!$("username").value || !$("password").value) {
    showResult(null, "Enter your user name and password.");
    return;
  }
  $("result").hidden = true;
  $("submit").disabled = true;
  $("submit").textContent = "Signing in…";
  try {
    await invoke("sign_in", {
      server: $("server").value,
      name: $("name").value,
      username: $("username").value,
      password: $("password").value,
    });
    $("password").value = "";
  } catch (problem) {
    showResult(null, String(problem));
    $("submit").disabled = false;
    $("submit").textContent = "Sign in";
  }
});

$("check-updates").addEventListener("click", async () => {
  renderUpdate({ kind: "checking", message: "Checking for updates…" });
  try {
    renderUpdate(await invoke("check_for_updates"));
  } catch (problem) {
    renderUpdate({ kind: "error", message: `Couldn't check for updates: ${problem}` });
  }
});

$("install-update").addEventListener("click", async () => {
  const action = updateKind === "ready_to_install" ? "install" : "download";
  try {
    if (updateKind === "ready_to_install") {
      await invoke("install_update");
    } else if (updateKind === "available") {
      renderUpdate(await invoke("download_update"));
    }
  } catch (problem) {
    renderUpdate({ kind: "error", message: `Couldn't ${action} update: ${problem}` });
  }
});

if (window.__TAURI__.event?.listen) {
  window.__TAURI__.event.listen("update-status", (event) => renderUpdate(event.payload));
}

window.addEventListener("hashchange", selectTabFromHash);

// The tray's Connection… opens #connection, and an update notice opens #about.
if (location.hash === "#about") {
  selectTab("about");
  load("connection");
} else {
  load(location.hash === "#connection" ? "connection" : "resume");
}
