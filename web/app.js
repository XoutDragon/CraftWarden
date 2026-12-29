// CraftWarden UI. It talks to the backend only through /api (see README).
import { agentsPage } from "./agents.js";
import { backupsTab } from "./backups.js";
import { brandingPage } from "./branding.js";
import { bedrockUpdater } from "./bedrock.js";

import { commandSuggestions } from "./complete.js";
import { contentTab } from "./content.js";
import { datapacksTab } from "./datapacks.js";
import { bedrockSwitch } from "./geyser.js";
import { accountsPage } from "./accounts.js";
import { auditPage } from "./audit.js";
import { twoStepSettings } from "./twostep.js";
import { singleSignOn, ssoNotes } from "./sso.js";
import { logsTab } from "./logs.js";
import { playersTab } from "./players.js";
import { abilities, motdEditor } from "./motd.js";
import { modpackPicker } from "./modpack.js";
import { serverImport } from "./serverimport.js";
import { safeUpdater } from "./updates.js";
import { curseForge } from "./curseforge.js";
import { optimizer } from "./optimize.js";
import { launcherEditor } from "./launchers.js";
import { packTab } from "./packlink.js";
import { pluginUI } from "./plugins.js";
import { networkUI } from "./networks.js";
import { filesTab } from "./files.js";
import { worldTab } from "./world.js";
import { restartsTab } from "./restarts.js";
import { serversPage } from "./servers.js";
import { portsPage } from "./ports.js";
import { pageBar } from "./bar.js";
import { helpPage } from "./help.js";

const $ = (id) => document.getElementById(id);

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

async function api(method, path, body) {
  let res;
  try {
    res = await fetch("/api" + path, { method, body: body === undefined ? undefined : JSON.stringify(body) });
  } catch {
    throw new Error("CraftWarden isn't responding. Check that it is still running.");
  }
  // The session ended. Reloading clears everything and shows sign-in.
  if (res.status === 401 && me) location.reload();
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({ error: `Request failed (${res.status})` }));
  if (!res.ok) throw Object.assign(new Error(capitalise(data.error)), { status: res.status });
  return data;
}
const capitalise = (s) => s.charAt(0).toUpperCase() + s.slice(1);

let me = null; // the signed-in account
// What the account's own role allows counts everywhere. What custom roles give
// counts on the servers named, or else on those the page is showing.
const can = (permission, ...ids) => {
  if (me.permissions.includes(permission)) return true;
  if (!ids.length) ids = selectedId ? [selectedId] : networks?.shownServers() ?? [];
  return ids.length > 0 && ids.every((id) => me.servers[id]?.includes(permission));
};
// Accounts is also where a role's manager chooses who is in it.
const mayOpen = (id) => !forAdmins.includes(id) || can("manage") || (id === "accounts" && me.manages) ||
  (id === "audit" && can("audit"));

let page = ""; // one of these while it is shown
let creating = ""; // the panel open beside the list, "create-server" or "create-network"
const pages = {
  help: "Help", settings: "Settings", account: "Account", accounts: "Accounts", agents: "AI agents", branding: "Branding", ports: "Port forwarding", audit: "Audit log",
};
const forAdmins = ["settings", "accounts", "agents", "branding", "ports", "audit"];
let servers = null; // null until the first event arrives
let kinds = []; // the types of server, from the backend
let selectedId = "";
let tab = "console";
let opened = ""; // the server and tab last opened
let source;
let updater; // set below, once its helpers exist

const current = () => servers?.find((s) => s.id === selectedId);
// "mods", "plugins" or "" for a server that takes neither.
const contentOf = (s) => kinds.find((k) => k.id === s?.kind)?.content ?? "";
let contentView, bedrock; // set below, once their helpers exist
let updates; // likewise
let optimize; // likewise
let plugins; // likewise
let networks; // likewise
let home; // likewise
const action = (name) => api("POST", `/servers/${selectedId}/${name}`);

// --- Navigation: #/ for all servers and networks, #/<server id>/<tab>,
// #/<server id>/extensions/<extension>, #/net-<network id>/<tab>, #/create-server
// and #/create-network for the panels beside the list, or #/ and the name of one
// of the pages above ---

function route() {
  if (location.hash.startsWith("#setup=")) return location.reload();
  if (!me) return;
  let [, id = "", t, extension = ""] = location.hash.split("/");
  // Each extension once had a tab of its own, so old addresses still work.
  if (t?.startsWith("plugin-")) [t, extension] = ["extensions", t.slice("plugin-".length)];
  page = Object.hasOwn(pages, id) && mayOpen(id) ? id : "";
  const wanted = Object.hasOwn(panels, id) ? id : "";
  if (wanted && !can("manage")) return location.replace("#/");
  const open = wanted !== creating;
  creating = wanted;
  tab = fixedTabs.some((x) => x.id === t) ? t : "console";
  // #/net-<id> is a network's page, whose extensions are its starting world's.
  const network = id.startsWith("net-") ? id.slice(4) : "";
  const server = Object.hasOwn(pages, id) || network || wanted ? "" : id;
  networks.open(network, t);
  if (server !== selectedId || !source || networks.watched() !== watching) {
    // Its question was about the server that was shown until now.
    $("confirm-dialog").close();
    selectedId = server;
    plugins.reset(server || networks.watched());
    connect();
  }
  plugins.select(extension);
  opened = "";
  render();
  if (open) openPanel();
  if (page === "accounts") accounts.load();
  if (page === "audit") audit.load();
  if (page === "account") sso.account(me);
  if (page === "agents") agents.load();
  if (page === "help") help.load();
  if (page === "branding") branding.load();
  if (page === "ports") ports.load();
}

// Each fills its panel in and says whether that worked.
const panels = { "create-server": () => fillCreate(), "create-network": () => networks.fillCreate() };
for (const id of Object.keys(panels)) {
  // Like a dialog's, for onDialogSubmit and the Cancel button. By then the
  // address may already be that of what was created.
  $(id).close = () => { if (location.hash === `#/${id}`) location.hash = "#/"; };
  $(id).onkeydown = (e) => { if (e.key === "Escape") $(id).close(); };
}

let closed = ""; // the panel that was open before

async function openPanel() {
  const id = creating;
  if (!id) {
    // Back to the button that opened it, as closing a dialog does.
    if (closed && location.hash === "#/") $(closed.replace("create", servers?.length ? "new" : "first"))?.focus();
    closed = "";
    return;
  }
  closed = id;
  const ok = await panels[id]();
  if (creating !== id) return;
  if (!ok) return $(id).close();
  $(id).scrollTop = 0;
  $(id).querySelector("input").focus();
}

let watching = ""; // the server whose console and plugins the stream carries

function connect() {
  source?.close();
  watching = networks.watched();
  const shownServer = selectedId || watching;
  source = new EventSource(`/api/events?server=${encodeURIComponent(shownServer)}`);
  source.onopen = () => { $("offline").hidden = true; clearLog(); };
  source.onerror = () => {
    $("offline").hidden = false;
    // Browsers give up after some failures; try again ourselves.
    if (source.readyState === EventSource.CLOSED) setTimeout(reconnect, 3000);
  };
  source.addEventListener("servers", (e) => {
    const first = servers === null;
    servers = JSON.parse(e.data);
    // The AI agents page shows servers by name, which have only now arrived.
    if (first && page === "agents") agents.load();
    if (selectedId && !current()) location.replace("#/"); // deleted
    render();
  });
  source.addEventListener("plugins", (e) => {
    const list = JSON.parse(e.data);
    plugins.set(shownServer, list);
    if (!selectedId) networks.plugins(list);
    render();
  });
  source.addEventListener("networks", (e) => {
    networks.set(JSON.parse(e.data));
    // The starting world is known only now.
    if (networks.watched() !== watching) {
      plugins.reset(selectedId || networks.watched());
      connect();
    }
    render();
  });
  source.addEventListener("icons", (e) => { home.set(JSON.parse(e.data)); render(); });
  source.addEventListener("log", (e) => addLines(JSON.parse(e.data)));
  // What custom roles give has changed, so the page is drawn anew with it.
  source.addEventListener("access", (e) => {
    if (JSON.stringify(JSON.parse(e.data) ?? {}) !== JSON.stringify(me.servers)) location.reload();
  });
}

async function reconnect() {
  try {
    if (!(await api("GET", "/session")).user) return location.reload();
  } catch { /* still unreachable; keep trying */ }
  connect();
}

// --- Rendering ---

const stateNames = {
  installing: "Setting up", failed: "Setup failed", stopped: "Stopped", starting: "Starting",
  running: "Running", stopping: "Stopping", crashed: "Crashed",
};

// One plain sentence for each type. A type without one still works.
const kindNotes = {
  vanilla: "Mojang's own server, with nothing added.",
  paper: "Runs faster than vanilla and supports plugins.",
  fabric: "Supports mods, which players often need to install too.",
  neoforge: "Supports mods, including most large modpacks for new versions.",
  forge: "Supports mods, including most large modpacks for older versions.",
  bedrock: "For phones, consoles and Windows players. Java Edition players can't join it.",
};
// Paper with Geyser and Floodgate. Not a type of its own to the backend.
const crossplay = { id: "geyser", name: "Geyser + Floodgate" };
kindNotes.geyser = "Paper that Bedrock players can join too, from phones and consoles.";
const kindName = (id) => kinds.find((k) => k.id === id)?.name ?? capitalise(id);
const release = (s) => (s.kind === "vanilla" ? s.version : `${kindName(s.kind)} ${s.version}`);
// Bedrock runs without Java, so it takes no memory limit.
const takesMemory = (kind) => kind !== "bedrock";

function render() {
  if (!servers) return;
  const s = current();
  for (const id of Object.keys(pages)) $(id).hidden = page !== id;
  networks.render();
  const atHome = !page && !selectedId && !networks.shown();
  $("lists").hidden = !atHome;
  $("lists").classList.toggle("split", !!creating);
  for (const id of Object.keys(panels)) $(id).hidden = creating !== id;
  $("empty").hidden = !atHome || servers.length > 0;
  $("home").hidden = !atHome || !servers.length;
  const [alone, groups] = networks.split(servers);
  if (atHome) home.render(alone, groups, servers);
  home.side(alone, groups, page ? {} : { server: selectedId, network: networks.selected() });
  const at = ["agents", "branding", "ports"].includes(page) ? "settings" : page || "servers";
  for (const id of ["servers", "help", "accounts", "audit", "settings", "account"]) {
    if (id === at && (id !== "servers" || atHome)) $(`nav-${id}`).setAttribute("aria-current", "page");
    else $(`nav-${id}`).removeAttribute("aria-current");
  }
  $("server").hidden = !!page || !s;
  document.title = [page ? pages[page] : s ? s.name : networks.title(), branding.name()].filter(Boolean).join(" – ");
  if (!s || page) return;

  // A world of a network is reached, and its plugins are, through the network.
  const network = networks.groupOf(s.id);
  $("more-worlds").hidden = !can("manage") || !!network;
  $("in-network").hidden = $("in-network-link").hidden = !network;
  if (network) {
    $("in-network-link").href = `#/net-${network.id}`;
    $("in-network-link").textContent = network.name;
  }
  home.showServer($("picture"), s);
  $("name").textContent = s.name;
  $("version").textContent = `${kindName(s.kind)}, Minecraft ${s.version}`;
  $("version").title = s.build ? `${kindName(s.kind)} build ${s.build}` : "";
  $("address").textContent = `${location.hostname}:${s.port}`;
  $("address").title = s.protocol === "udp"
    ? "Copy address. Players outside your network need your router to forward this port for both TCP and UDP."
    : "Copy address";
  $("state").replaceChildren(el("span", { className: `dot ${s.state}` }), stateNames[s.state]);

  const up = s.state === "running" || s.state === "starting";
  $("start").hidden = !can("control") || !["stopped", "crashed"].includes(s.state);
  $("install").hidden = !can("manage") || s.state !== "failed";
  $("restart").hidden = !can("control") || s.state !== "running";
  // One that is about to start again after a crash can be told not to.
  $("stop").hidden = !can("control") || !(up || s.restartAt);
  $("kill").hidden = !can("manage") || s.state !== "stopping";

  let notice = s.job?.step || s.message;
  if (!s.job && s.restartAt) notice += ` It starts again at ${new Date(s.restartAt).toLocaleTimeString()}. Press Stop to keep it off.`;
  if (!notice && s.needsRestart) notice = "Restart the server to apply your changes.";
  if (!notice) notice = s.backupWarning;
  $("notice").hidden = !notice;
  $("notice-text").textContent = notice;
  $("notice-progress").hidden = !s.job;
  const holdsFiles = ["backup", "restore", "update"].includes(s.job?.kind);
  // An update can be stopped while it tries the new version, but not restarted.
  if (s.job?.kind === "update") $("restart").hidden = true;
  updates.render(s);
  optimize.render(s);
  $("start").disabled = holdsFiles;
  $("restart").disabled = holdsFiles;
  $("notice-progress").value = s.job?.progress ?? 0;

  const live = s.startedAt !== null;
  $("stat-players").textContent = live ? `${s.players.length} of ${s.maxPlayers}` : "–";
  const used = live && s.usedMB ? `${gb(s.usedMB)} used` : "";
  const limit = takesMemory(s.kind) ? `${gb(s.memoryMB)} limit` : "";
  $("stat-memory").textContent = [used, limit].filter(Boolean).join(", ") || "–";
  $("stat-cpu").textContent = live && s.usedMB ? `${Math.round(s.cpu)}%` : "–";
  renderUptime();
  updater.render(s);

  // A tab the server doesn't have, such as Mods on vanilla, shows the console.
  datapacks.see(s);
  world.see(s);
  const shown = fixedTabs.find((t) => t.id === tab && t.allowed()) ?? fixedTabs[0];
  for (const t of fixedTabs) $(`panel-${t.id}`).hidden = shown !== t;
  for (const [id, ids = [id]] of sidePages) {
    const there = fixedTabs.filter((t) => ids.includes(t.id) && t.allowed());
    const link = $(`side-${id}`), here = there.includes(shown);
    link.hidden = !there.length;
    if (there.length) link.href = `#/${s.id}/${(here ? shown : there[0]).id}`;
    if (here) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
    if (ids.length === 1) continue;
    $(`${id}-tabs`).hidden = !here || there.length < 2;
    for (const tabId of ids) {
      $(`tab-${tabId}`).setAttribute("aria-selected", shown.id === tabId);
      $(`tab-${tabId}`).hidden = !there.some((t) => t.id === tabId);
    }
  }
  showBar();
  $("all-players").hidden = !can("command");
  $("all-players").href = `#/${s.id}/players`;
  const takes = contentOf(s);
  $("tab-content").textContent = capitalise(takes);
  // A tab is opened once the server is known, then told of each change.
  if (opened !== `${s.id}/${shown.id}`) {
    opened = `${s.id}/${shown.id}`;
    shown.open?.(s);
  } else shown.update?.(s);
  $("command-form").hidden = !can("command");
  if ($("command").disabled === live) suggestions.forget();
  $("command").disabled = !live;
  $("command").placeholder = live ? "Type a command, such as say Hello" : "Start the server to send commands";
  renderPlayers(s);
}

const gb = (mb) => `${(mb / 1024).toFixed(1).replace(/\.0$/, "")} GB`;

function renderUptime() {
  const s = current();
  if (!s) return;
  if (!s.startedAt) { $("stat-uptime").textContent = "–"; return; }
  const min = Math.max(0, Math.floor((Date.now() - new Date(s.startedAt)) / 60000));
  $("stat-uptime").textContent = min < 1 ? "Under a minute"
    : min < 60 ? `${min} min` : `${Math.floor(min / 60)} h ${min % 60} min`;
}
setInterval(renderUptime, 15000);

const quoted = (name) => (name.includes(" ") ? `"${name}"` : name);

let shownPlayers = "";
function renderPlayers(s) {
  // Rebuild only on change, so buttons keep focus while stats update.
  const key = JSON.stringify([s.id, s.players]);
  if (key === shownPlayers) return;
  shownPlayers = key;
  if (!s.players.length) {
    $("players").replaceChildren(el("li", { className: "none", textContent: "Nobody is online." }));
    return;
  }
  if (!can("command")) {
    $("players").replaceChildren(...s.players.map((p) => el("li", {}, p)));
    return;
  }
  $("players").replaceChildren(...s.players.map((p) => el("li", {}, p, el("div", {},
    el("button", { className: "link", textContent: "Make operator", onclick: () => confirmAction({
      title: `Make ${p} an operator?`, body: "Operators can use every command, including stopping the server.",
      button: "Make operator", run: () => sendCommand(`op ${quoted(p)}`) }) }),
    el("button", { className: "link", textContent: "Kick", onclick: () => confirmAction({
      title: `Kick ${p}?`, body: "They can rejoin straight away.",
      button: "Kick", run: () => sendCommand(`kick ${quoted(p)}`) }) })))));
}

// --- Console ---

const log = $("log");
const hint = "Console output appears here when the server starts.";
let following = true;

function clearLog() {
  log.replaceChildren(el("div", { className: "hint", textContent: hint }));
  following = true;
  $("jump").hidden = true;
}

// What is wrong according to a line of a log: "err", "warn" or nothing.
const problemIn = (text) => (/[/[](ERROR|FATAL|SEVERE)\]|:\d{3} ERROR\]/.test(text) ? "err"
  : /[/[]WARN(ING)?\]|:\d{3} WARN\]/.test(text) ? "warn" : "");

function addLines(lines) {
  log.querySelector(".hint")?.remove();
  log.append(...lines.map((text) => {
    const kind = text.startsWith("> ") ? "sent" : problemIn(text);
    return el("div", { className: kind, textContent: text });
  }));
  while (log.childElementCount > 2000) log.firstChild.remove();
  if (following) log.scrollTop = log.scrollHeight;
  $("jump").hidden = following;
}

log.addEventListener("scroll", () => {
  following = log.scrollHeight - log.scrollTop - log.clientHeight < 30;
  if (following) $("jump").hidden = true;
});
$("jump").onclick = () => { log.scrollTop = log.scrollHeight; };

const sendCommand = (command) => api("POST", `/servers/${selectedId}/command`, { command });
const history = [];
let historyAt = 0;
const suggestions = commandSuggestions({ $, el, api, serverID: () => selectedId });

$("command-form").onsubmit = async (e) => {
  e.preventDefault();
  const text = $("command").value.trim();
  if (!text) return;
  suggestions.close();
  try {
    await sendCommand(text);
    history.push(text);
    historyAt = history.length;
    $("command").value = "";
  } catch (err) { toast(err.message); }
};
$("command").onkeydown = (e) => {
  if (suggestions.key(e)) return;
  const step = { ArrowUp: -1, ArrowDown: 1 }[e.key];
  if (!step) return;
  e.preventDefault();
  historyAt = Math.min(history.length, Math.max(0, historyAt + step));
  $("command").value = history[historyAt] ?? "";
};

// --- Settings ---

// Settings most people change. Everything else in server.properties is listed
// under "All other settings", so nothing depends on this list being complete.
const known = [
  ["Game", [
    ["allow-cheats", "Allow cheats", "bool"],
    ["gamemode", "Game mode", ["survival", "creative", "adventure", "spectator"]],
    ["difficulty", "Difficulty", ["peaceful", "easy", "normal", "hard"]],
    ["hardcore", "Hardcore", "bool"],
    ["pvp", "Players can hurt each other", "bool"],
    ["level-seed", "World seed", "text", "Only used when a new world is created."],
  ]],
  ["Players and access", [
    ["max-players", "Most players at once", "number"],
    ["white-list", "Only allow listed players", "bool", "Add players on the Players page."],
    ["allow-list", "Only allow listed players", "bool", "Add players on the Players page."],
    ["online-mode", "Check Minecraft accounts", "bool", "Turning this off lets anyone join under any name."],
    ["server-port", "Port", "number"],
  ]],
  ["Performance", [
    ["view-distance", "View distance (chunks)", "number"],
    ["simulation-distance", "Simulation distance (chunks)", "number"],
    ["tick-distance", "Simulation distance (chunks)", "number"],
  ]],
];

// General holds what most people change. Advanced holds the JVM arguments and
// every other line of server.properties. Each is a form saved on its own.
const settingsTabs = {
  general: { form: "panel-settings", status: "save-status", fields: "settings-fields", loaded: "", original: {} },
  advanced: { form: "panel-advanced", status: "advanced-status", fields: "advanced-fields", loaded: "", original: {} },
};
// The names shown for settings, for saying which of them need a restart.
const labels = new Map(known.flatMap(([, items]) => items.map(([key, label]) => [key, label])));
// These have an editor of their own.
for (const key of ["motd", "server-name"]) labels.set(key, "Server list message");

function control(key, type, value) {
  if (type === "bool") return el("input", { type: "checkbox", name: key, checked: value === "true" });
  if (Array.isArray(type)) {
    // Old versions store numbers here; keep whatever is in the file.
    const options = type.includes(value) ? type : [value, ...type];
    return el("select", { name: key }, ...options.map((o) => el("option", { value: o, textContent: capitalise(o), selected: o === value })));
  }
  return el("input", { name: key, value, type, autocomplete: "off" });
}

const field = (label, input, help) => {
  const span = el("span", { textContent: label });
  if (help) span.append(el("small", { textContent: help }));
  return el("label", { className: "field" }, span, input);
};

const readForm = (pane) => Object.fromEntries([...document.querySelectorAll(
  `#${pane.fields} [name], #${pane.form} #jvm:not([hidden]) [name]`)]
  .map((i) => [i.name, i.type === "checkbox" ? String(i.checked) : i.value]));

function generalFields(s, system, values) {
  const server = el("fieldset", {}, el("legend", { textContent: "Server" }),
    field("Name", el("input", { name: "panel:name", value: s.name, maxLength: 40, required: true })));
  if (takesMemory(s.kind) && can("manage")) server.append(field("Memory limit", memorySelect(system.memoryMB, s.memoryMB, "panel:memory")));
  const groups = [server];
  for (const [title, items] of known) {
    const present = items.filter(([key]) => values.has(key));
    if (!present.length) continue;
    groups.push(el("fieldset", {}, el("legend", { textContent: title }),
      ...present.map(([key, label, type, help]) => field(label, control(key, type, values.get(key)), help))));
  }
  if (!values.size) groups.push(el("p", { textContent: "More settings appear here after the server has started once." }));
  return groups;
}

function advancedFields(values) {
  const rest = [...values].filter(([key]) => !labels.has(key)).sort(([a], [b]) => a.localeCompare(b));
  if (!rest.length) return [el("p", { textContent: "More settings appear here after the server has started once." })];
  return [el("fieldset", {}, el("legend", { textContent: "All other settings" }),
    ...rest.map(([key, value]) => field(key,
      control(key, value === "true" || value === "false" ? "bool" : /password|secret/.test(key) ? "password" : "text", value))))];
}

// The settings under Advanced that have the words looked for in their name.
function findSettings() {
  const words = $("advanced-find").value.toLowerCase().split(/[\s-]+/).filter(Boolean);
  const rows = [...$("advanced-fields").querySelectorAll(".field")];
  for (const row of rows) {
    const name = row.textContent.toLowerCase();
    row.hidden = !words.every((w) => name.includes(w));
  }
  // The type of server decides whether #jvm is there at all, so this is apart.
  const java = words.every((w) => "java jvm arguments memory".includes(w));
  $("jvm").classList.toggle("unfound", !java);
  $("advanced-none").hidden = !rows.length || java || rows.some((row) => !row.hidden);
}
$("advanced-find").oninput = findSettings;
// Enter would save the form around it.
$("advanced-find").onkeydown = (e) => { if (e.key === "Enter") e.preventDefault(); };

async function loadSettings(name) {
  const pane = settingsTabs[name];
  const id = selectedId;
  if (!id) return;
  $(pane.status).textContent = "";
  pane.loaded = "";
  try {
    const [props, system, list] = await Promise.all([
      api("GET", `/servers/${id}/properties`), api("GET", "/system"), api("GET", "/servers")]);
    const s = list.find((x) => x.id === id);
    if (id !== selectedId || !s) return;
    const values = new Map(props.map((p) => [p.key, p.value]));
    // A network decides these for its worlds.
    const network = networks.of(id);
    if (network) for (const key of ["server-port", "online-mode", "server-ip", "motd"]) values.delete(key);
    if (name === "general") {
      // A Bedrock server needs no switch to let Bedrock players in.
      const offered = can("content") && s.kind !== "bedrock";
      $("bedrock").hidden = !offered;
      if (offered) bedrock.load(id);
      $(pane.fields).replaceChildren(...generalFields(s, system, values));
      listing = { id, values };
      showListing();
    } else {
      // Only Java takes JVM arguments.
      const java = takesMemory(s.kind);
      const args = java ? (await api("GET", `/servers/${id}/jvm-args`)).args : "";
      if (id !== selectedId) return;
      $("jvm").hidden = !java;
      $("jvm").querySelector("textarea").value = args;
      $(pane.fields).replaceChildren(...advancedFields(values));
      $("advanced-find").value = "";
      findSettings();
    }
    if (network) {
      const note = el("p", { className: "notice" }, "This world is in a network, which sets its port, address, account checking and message in the server list. ",
        el("a", { href: `#/net-${network.id}`, textContent: "Open the network" }));
      // Under the name and memory limit on General, on top on Advanced.
      const box = $(pane.fields);
      box.insertBefore(note, box.children[name === "general" ? 1 : 0] ?? null);
    }
    pane.loaded = id;
    pane.original = readForm(pane);
  } catch (err) {
    $(pane.fields).replaceChildren(el("p", { className: "error", textContent: err.message }));
  }
}

// --- The server in Minecraft's list ---

let listing = { id: "", values: new Map() }; // the settings it is drawn from

function listed(s) {
  const { values } = listing;
  const bedrock = s.kind === "bedrock", key = bedrock ? "server-name" : "motd";
  return {
    name: s.name, icon: home.listIcon(s.id), most: values.get("max-players") ?? "20",
    code: values.get(key) ?? "", can: bedrock ? abilities.bedrock : s.kind === "paper" ? abilities.any : abilities.basic,
    async save(value) {
      const result = await api("PATCH", `/servers/${s.id}/properties`, [{ key, value }]);
      values.set(key, value);
      showListing();
      return saved([result]);
    },
  };
}

function showListing() {
  const s = current();
  if (!s || listing.id !== s.id) return;
  // A network has one message for all its worlds.
  const own = listing.values.size > 0 && !networks.of(s.id);
  $("listing").hidden = $("edit-motd").hidden = !own;
  $("listing-title").textContent = own ? "In Minecraft's server list" : "Picture";
  if (own) motd.preview($("listing"), listed(s));
}

// saved says what a save did, given what the server told of it.
function saved(results) {
  const waiting = results.flatMap((r) => r?.restart ?? []);
  const done = results.flatMap((r) => r?.applied ?? []);
  const list = (keys) => keys.map((k) => labels.get(k) ?? k).join(", ");
  return [
    "Saved.",
    done.length ? `In effect now: ${list(done)}.` : "",
    waiting.length ? `Restart the server to apply: ${list(waiting)}.` : "",
  ].filter(Boolean).join(" ");
}

async function saveSettings(pane, button) {
  const id = pane.loaded;
  if (id !== selectedId) return;
  const now = readForm(pane);
  const changed = Object.keys(now).filter((k) => now[k] !== pane.original[k]);
  if (!changed.length) { $(pane.status).textContent = "Nothing has changed."; return; }
  if (button) button.disabled = true;
  try {
    const results = [];
    const props = changed.filter((k) => !k.startsWith("panel:")).map((key) => ({ key, value: now[key] }));
    if (props.length) results.push(await api("PATCH", `/servers/${id}/properties`, props));
    if (changed.includes("panel:name") || changed.includes("panel:memory")) {
      await api("PATCH", `/servers/${id}`, { name: now["panel:name"], memoryMB: Number(now["panel:memory"] ?? current()?.memoryMB ?? 0) });
      const s = current();
      if (changed.includes("panel:memory") && s?.startedAt) results.push({ restart: ["Memory limit"] });
    }
    if (changed.includes("panel:jvm")) {
      await api("PUT", `/servers/${id}/jvm-args`, { args: now["panel:jvm"] });
      if (current()?.startedAt) results.push({ restart: ["JVM arguments"] });
    }
    pane.original = now;
    $(pane.status).textContent = saved(results);
  } catch (err) {
    $(pane.status).textContent = err.message;
  } finally {
    if (button) button.disabled = false;
  }
}

for (const pane of Object.values(settingsTabs)) {
  $(pane.form).onsubmit = (e) => { e.preventDefault(); saveSettings(pane, e.submitter); };
}

function memorySelect(totalMB, selected, name) {
  const total = totalMB || 32768;
  const sizes = [1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64].map((g) => g * 1024).filter((mb) => mb <= total);
  if (!sizes.includes(selected)) sizes.push(selected);
  sizes.sort((a, b) => a - b);
  return el("select", { name }, ...sizes.map((mb) => el("option", { value: mb, textContent: gb(mb), selected: mb === selected })));
}

// --- Dialogs and actions ---

// Runs a dialog's action, keeping it open with the reason if that fails.
function onDialogSubmit(dialog, run) {
  const form = dialog.querySelector("form");
  const error = dialog.querySelector(".error");
  error.hidden = true;
  form.onsubmit = async (e) => {
    e.preventDefault();
    const button = form.querySelector(".buttons button:not([data-close])");
    button.disabled = true;
    error.hidden = true;
    try {
      // false keeps the dialog open, to ask for something more.
      if ((await run(form)) !== false) dialog.close();
    } catch (err) {
      if (dialog.open === false) return toast(err.message); // closed meanwhile
      error.textContent = err.message;
      error.hidden = false;
    } finally { button.disabled = false; }
  };
}
for (const b of document.querySelectorAll("[data-close]")) b.onclick = () => b.closest("dialog, .panel").close();

// With type, that name has to be typed before the button works.
function confirmAction({ title, body, button, run, type = "" }) {
  const d = $("confirm-dialog"), name = $("confirm-name"), act = d.querySelector(".btn.danger");
  $("confirm-type").hidden = !type;
  $("confirm-type").querySelector("b").textContent = type;
  name.value = "";
  act.disabled = !!type;
  name.oninput = () => { act.disabled = name.value.trim() !== type.trim(); };
  d.querySelector("h2").textContent = title;
  d.querySelector(".body").textContent = body;
  act.textContent = button;
  onDialogSubmit(d, run);
  d.showModal();
}

// Which request for a version list is the latest, so a slow one can't win.
let versionRequest = 0;

async function loadVersions(form) {
  const request = ++versionRequest;
  const kind = form.elements.kind.value;
  const select = form.elements.version;
  const button = form.querySelector(".buttons button:not([data-close])");
  const error = form.querySelector(".error");
  button.disabled = select.disabled = true;
  error.hidden = true;
  select.replaceChildren(el("option", { value: "", textContent: "Loading versions…" }));
  try {
    const versions = await api("GET", kind === crossplay.id ? "/geyser/versions" : `/versions?kind=${encodeURIComponent(kind)}`);
    if (request !== versionRequest) return;
    select.replaceChildren(...versions.map((v, i) => el("option", { value: v, textContent: i ? v : `${v} (newest)` })));
    select.disabled = false;
    if (form.elements.from.value === "type") button.disabled = false;
  } catch (err) {
    if (request !== versionRequest || form.elements.from.value !== "type") return;
    select.replaceChildren();
    error.textContent = err.message;
    error.hidden = false;
  }
}

// A type's own drawing, or a plain block for one without.
function kindPicture(id) {
  const img = el("img", { src: `art/${id}.svg`, alt: "" });
  img.onerror = () => { img.onerror = null; img.src = "art/earth.svg"; };
  return el("span", { className: "picture" }, img);
}

async function fillCreate() {
  const d = $("create-server");
  const form = $("create-form");
  try {
    const system = await api("GET", "/system");
    form.reset();
    const picked = () => {
      $("create-memory").hidden = !takesMemory(form.elements.kind.value);
      loadVersions(form);
    };
    const types = kinds.flatMap((k) => (k.id === "paper" && !k.unavailable ? [k, crossplay] : [k]));
    $("kind-choices").replaceChildren(...types.map((k, i) => k.unavailable
      // Not a choice on this computer, with the reason in its place.
      ? el("p", { className: "none" }, kindPicture(k.id), el("small", { className: "what", textContent: `${k.name}: ${k.unavailable}` }))
      : el("label", {},
        el("input", { type: "radio", name: "kind", value: k.id, checked: i === 0, onchange: picked }),
        kindPicture(k.id), el("span", { className: "what" }, el("strong", { textContent: k.name }), el("small", { textContent: kindNotes[k.id] ?? "" })))));
    $("create-memory").hidden = false;
    const total = system.memoryMB || 8192;
    form.elements.memory.replaceWith(memorySelect(system.memoryMB, total >= 8192 ? 4096 : total >= 4096 ? 2048 : 1024, "memory"));
  } catch (err) { toast(err.message); return false; }
  const create = form.querySelector(".buttons button:not([data-close])");
  const chooseSource = () => {
    const from = form.elements.from.value;
    for (const id of ["type", "pack", "import"]) $(`from-${id}`).hidden = $(`from-${id}`).disabled = id !== from;
    form.querySelector(".error").hidden = true;
    ready();
  };
  const ready = () => {
    const from = form.elements.from.value;
    $("create-memory").hidden = from === "type" ? !takesMemory(form.elements.kind.value) : from === "import" && !imports.takesMemory();
    create.disabled = !{ type: () => form.elements.version.value, pack: packs.uploadId, import: imports.ready }[from]();
    // Several servers at once have a name each, and are followed on this page.
    const many = from === "import" && imports.several();
    $("create-name").hidden = form.elements.name.disabled = many;
    create.hidden = from === "import" && imports.busy();
    create.textContent = many ? imports.action() : "Create server";
    if (create.hidden) $("create-memory").hidden = true;
    form.querySelector(".buttons [data-close]").textContent = create.hidden ? "Close" : "Cancel";
  };
  for (const radio of form.elements.from) radio.onchange = chooseSource;
  packs.reset(form);
  imports.reset(form, () => { if (form.elements.from.value === "import") ready(); }, () => { form.elements.from.value = "import"; chooseSource(); });
  chooseSource();
  onDialogSubmit(d, async () => {
    const server = { name: form.elements.name.value, memoryMB: Number(form.elements.memory.value) };
    if (form.elements.from.value === "pack") {
      if (!packs.uploadId()) throw new Error("Choose a modpack first.");
      server.pack = { uploadId: packs.uploadId() };
    } else if (form.elements.from.value === "import") {
      if (!imports.ready()) throw new Error("Choose a server to import first.");
      if (imports.several()) {
        await imports.start(server.memoryMB);
        return false;
      }
      Object.assign(server, imports.choice());
    } else {
      const kind = form.elements.kind.value;
      server.kind = kind === crossplay.id ? "paper" : kind;
      server.geyser = kind === crossplay.id;
      server.version = form.elements.version.value;
    }
    const s = await api("POST", "/servers", server);
    location.hash = `#/${s.id}/console`;
  });
  loadVersions(form);
  return true;
}
$("new-server").onclick = $("first-server").onclick = () => { location.hash = "#/create-server"; };
const curse = curseForge({ $, api, toast: (text) => toast(text) });
const packs = modpackPicker({ $, el, api, kindName, curse });
const imports = serverImport({ $, el, api, kindName, kinds: () => kinds });

const attempt = (fn) => async () => { try { await fn(); } catch (err) { toast(err.message); } };

const startServer = (id) => attempt(async () => {
  const post = (name) => api("POST", `/servers/${id}/${name}`);
  if (servers.find((s) => s.id === id).eula) return post("start");
  if (!can("manage")) throw new Error("An admin has to accept the Minecraft EULA before this server can start.");
  const d = $("eula-dialog");
  onDialogSubmit(d, async () => { await post("eula"); await post("start"); });
  d.showModal();
})();
// Whoever is playing is thrown out, so ask first when someone is.
const stopServer = (verb, name, id) => attempt(async () => {
  const playing = servers.find((s) => s.id === id).players.length;
  const run = () => api("POST", `/servers/${id}/${name}`);
  if (!playing) return run();
  confirmAction({
    title: `${verb} with ${playing === 1 ? "1 player" : `${playing} players`} online?`,
    body: `${playing === 1 ? "They are" : "They are all"} disconnected. The world is saved first.`,
    button: `${verb} server`, run });
})();
function deleteServer(id) {
  const { name } = servers.find((s) => s.id === id), network = networks.of(id);
  confirmAction({
    title: `Delete ${name}?`, button: "Delete server", type: name,
    body: `${network ? `It leaves ${network.name} first. ` : ""}The world and files move to the panel's data/trash folder. You can get them back from there by hand. Its backups stay in data/backups.`,
    run: () => api("DELETE", network ? `/networks/${network.id}/worlds/${id}?files=delete` : `/servers/${id}`) });
}
const isDown = (s) => ["stopped", "crashed", "failed"].includes(s.state);
// What a server's card offers. What can't be done now says why.
function serverMenu(id) {
  const s = servers.find((x) => x.id === id), down = isDown(s), items = [];
  const busy = s.job ? "Busy" : "";
  if (can("control", id)) {
    items.push({ text: "Start", run: () => startServer(id), off: s.state === "failed" ? "Setup failed" : !down ? "Already on" : busy },
      { text: "Restart", run: () => stopServer("Restart", "restart", id), off: s.state === "running" ? busy : "Not running" },
      { text: "Stop", run: () => stopServer("Stop", "stop", id), off: (down && !s.restartAt) || ["stopping", "installing"].includes(s.state) ? "Not running" : "" });
  }
  if (can("manage")) items.push({ text: "Delete…", danger: true, run: () => deleteServer(id), off: down ? busy : "Stop it first" });
  return items;
}
$("start").onclick = () => startServer(selectedId);
$("install").onclick = attempt(() => action("install"));
$("restart").onclick = () => stopServer("Restart", "restart", selectedId);
$("stop").onclick = () => stopServer("Stop", "stop", selectedId);
$("kill").onclick = () => confirmAction({
  title: "Force stop this server?", body: "Anything since the last world save will be lost. Use this only if stopping seems stuck.",
  button: "Force stop", run: () => action("kill") });
$("delete").onclick = () => deleteServer(selectedId);
$("address").onclick = attempt(async () => {
  const address = $("address").textContent;
  // Browsers only offer copying over HTTPS or from this computer.
  if (!navigator.clipboard) return toast(`The address is ${address}`);
  await navigator.clipboard.writeText(address);
  toast("Address copied.");
});
let toastTimer;
function toast(text) {
  $("toast").textContent = text;
  $("toast").hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { $("toast").hidden = true; }, 5000);
}

plugins = pluginUI({ $, el, api, can, toast, confirmAction });
home = serversPage({ $, el, api, can, toast, onDialogSubmit, stateNames, release, takesMemory, gb,
  power: { server: serverMenu, network: (id) => networks.menu(id) } });
home.onChange(render);
const help = helpPage({ $, toast });
const motd = motdEditor({ $, el, toast, onDialogSubmit });
$("edit-motd").onclick = () => motd.open(listed(current()));
$("change-picture").onclick = () => home.chooseForServer(current());
networks = networkUI({ home, motd, $, el, api, can, toast, confirmAction, onDialogSubmit, plugins, memorySelect, gb, stateNames,
  servers: () => servers ?? [], kinds: () => kinds, current, startServer });
$("add-world").onclick = () => networks.addWorld(networks.ofOne(selectedId));
$("new-network").onclick = $("first-network").onclick = () => { location.hash = "#/create-network"; };
const world = worldTab({ $, el, api, can, toast, attempt, curse });
const datapacks = datapacksTab({ $, el, api, can, toast, confirmAction, attempt });

// The tabs of a server, in the order shown. Each has a button tab-<id> and a
// panel panel-<id> in index.html.
const fixedTabs = [
  { id: "console", allowed: () => true },
  playersTab({ $, el, api, can, toast, confirmAction }),
  logsTab({ $, el, api, can, problemIn }),
  {
    id: "content", allowed: () => !!contentOf(current()),
    open: (s) => { contentView.open(s.id); contentView.render(s, contentOf(s)); },
    update: (s) => contentView.render(s, contentOf(s)),
  },
  world,
  datapacks,
  filesTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }),
  backupsTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }),
  packTab({ $, el, api, can, toast, confirmAction }),
  plugins.tab,
  {
    id: "settings", allowed: () => can("config"),
    open: () => loadSettings("general"), update: () => { bedrock.render(); showListing(); },
  },
  restartsTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }),
  { id: "advanced", allowed: () => can("manage"), open: () => loadSettings("advanced") },
];
// The pages in a server's bar, and the tabs of those that have some.
const sidePages = [["console", ["console", "logs"]], ["players", ["players", "invite"]], ["addons", ["content", "datapacks"]],
  ["backups"], ["world"], ["files"], ["extensions"], ["settings", ["settings", "restarts", "advanced"]]];
const showBar = pageBar($("server-bar"));
for (const [, ids = []] of sidePages) {
  for (const id of ids) $(`tab-${id}`).onclick = () => { location.hash = `#/${selectedId}/${id}`; };
}

launcherEditor({ $, el, api, toast, confirmAction });
contentView = contentTab({ $, el, api, toast, confirmAction, can, current, curse });
updater = bedrockUpdater({ $, api, confirmAction, attempt, current });
updates = safeUpdater({ $, el, api, can, current });
optimize = optimizer({ $, el, api, can, toast, current });
bedrock = bedrockSwitch({ $, api, toast, current });
const branding = brandingPage({ $, el, api, toast, renamed: render });
const sso = singleSignOn({ $, el, api, can, toast, confirmAction, onDialogSubmit });
const accounts = accountsPage({ $, el, api, can, toast, confirmAction, onDialogSubmit, me: () => me, servers: () => servers ?? [], sso });
const ports = portsPage({ $, el, api, toast, confirmAction });
const audit = auditPage({ $, el, api, toast, servers: () => servers ?? [], networks: (id) => networks.name(id) });
const twoStep = twoStepSettings({ $, el, api, toast, onDialogSubmit });
const agents = agentsPage({ $, el, api, toast, confirmAction, servers: () => servers });

// --- Accounts and signing in ---

$("change-password").onclick = () => {
  const d = $("password-dialog");
  d.querySelector("form").reset();
  onDialogSubmit(d, async (form) => {
    await api("POST", "/password", { current: form.elements.current.value, new: form.elements.new.value });
    toast("Password changed.");
  });
  d.showModal();
};

$("sign-out").onclick = attempt(async () => {
  await api("POST", "/logout");
  location.hash = "";
  location.reload();
});

$("new-user").onclick = () => {
  const d = $("user-dialog");
  const form = d.querySelector("form");
  form.reset();
  onDialogSubmit(d, async () => {
    await api("POST", "/users", {
      name: form.elements.name.value, password: form.elements.password.value, role: form.elements.role.value });
    accounts.load();
  });
  d.showModal();
};

// back is what came of a visit to a single sign-on provider: a note from
// ssoNotes, or "code/…" when a code is still needed.
function showSignIn(setupNeeded, code, back) {
  const form = $("signin-form");
  const error = form.querySelector(".error");
  const button = form.querySelector("button");
  $("signin").hidden = false;
  if (setupNeeded) {
    $("signin-title").textContent = "Welcome to CraftWarden";
    $("signin-intro").hidden = $("code-field").hidden = $("password-help").hidden = false;
    form.elements.code.value = code;
    form.elements.code.required = true;
    form.elements.password.minLength = 10;
    form.elements.password.autocomplete = "new-password";
    button.textContent = "Create account";
  }
  let challenge = ""; // set once the password has passed and a code is needed
  const fail = (message) => {
    error.textContent = message;
    error.hidden = false;
  };
  const askCode = (ticket) => {
    challenge = ticket;
    for (const name of ["name", "password"]) {
      form.elements[name].required = false;
      form.elements[name].closest("label").hidden = true;
    }
    $("totp-field").hidden = false;
    $("sso-buttons").hidden = true;
    form.elements.totp.required = true;
    form.elements.totp.focus();
  };
  if (back.startsWith("code/")) askCode(back.slice("code/".length));
  else if (ssoNotes[back]) fail(ssoNotes[back]);
  if (!setupNeeded) sso.offer(fail);
  form.onsubmit = async (e) => {
    e.preventDefault();
    button.disabled = true;
    error.hidden = true;
    const account = { name: form.elements.name.value, password: form.elements.password.value };
    try {
      if (setupNeeded) await api("POST", "/setup", { code: form.elements.code.value.trim(), ...account });
      else if (challenge) await api("POST", "/login/code", { challenge, code: form.elements.totp.value });
      else {
        const next = await api("POST", "/login", account);
        if (next?.challenge) {
          askCode(next.challenge);
          button.disabled = false;
          return;
        }
      }
      location.reload();
    } catch (err) {
      fail(err.message);
      button.disabled = false;
    }
  };
}

const roleNotes = {
  none: "Custom roles decide what you can see and do here.",
  viewer: "You are a viewer: you can watch servers and their consoles.",
  operator: "You are an operator: you can also start, stop and restart servers, and run commands.",
  admin: "You are an admin: you can do everything.",
};

async function boot() {
  // The setup link carries the code after "#". Take it out of the address bar.
  const code = location.hash.startsWith("#setup=") ? location.hash.slice("#setup=".length) : "";
  // So does coming back from a single sign-on provider.
  const back = location.hash.startsWith("#/sso/") ? location.hash.slice("#/sso/".length) : "";
  if (code || back) window.history.replaceState(null, "", location.pathname);
  let session;
  try {
    // The looks come first, so nothing changes its face once it is shown.
    [session] = await Promise.all([api("GET", "/session"), branding.start()]);
  } catch (err) {
    toast(err.message);
    setTimeout(() => location.reload(), 3000);
    return;
  }
  if (!session.user) return showSignIn(session.setupNeeded, code, back);
  me = session.user;
  try {
    kinds = await api("GET", "/kinds");
  } catch (err) { toast(err.message); }
  $("side").hidden = $("main").hidden = false;
  api("GET", "/system").then(home.computer).catch(() => {});
  $("who").textContent = me.name;
  $("account-name").textContent = me.name;
  twoStep.show(me);
  if (ssoNotes[back]) toast(ssoNotes[back]);
  $("avatar").textContent = me.name.charAt(0).toUpperCase();
  $("who-role").textContent = roleNotes[me.role] ?? "";
  $("nav-accounts").hidden = !mayOpen("accounts");
  $("nav-audit").hidden = !mayOpen("audit");
  $("nav-settings").hidden = !can("manage");
  $("delete").closest(".remove").hidden = !can("manage");
  if (can("manage")) curse.refresh();
  $("new-server").hidden = !can("manage");
  $("first-server").hidden = !can("manage");
  $("new-network").hidden = $("first-network").hidden = !can("manage");
  if (!can("manage")) {
    $("empty-title").textContent = "No servers yet";
    $("empty-text").textContent = me.role === "none" ? "An admin can give you a role on some." : "An admin can create one.";
  }
  route();
  if (me.needsTwoStep.length) toast("Turn on two-step sign-in under your account: some of your roles need it.");
}

// On a phone the side is a bar at the top, and Menu opens the rest of it.
function openMenu(on) {
  $("side").classList.toggle("open", on);
  $("side-menu").setAttribute("aria-expanded", on);
}
$("side-menu").onclick = () => openMenu(!$("side").classList.contains("open"));
$("side").addEventListener("click", (e) => { if (e.target.closest("a")) openMenu(false); });
$("side").addEventListener("keydown", (e) => {
  if (e.key !== "Escape" || !$("side").classList.contains("open")) return;
  openMenu(false);
  $("side-menu").focus();
});
document.addEventListener("click", (e) => { if (!$("side").contains(e.target)) openMenu(false); });

window.addEventListener("hashchange", route);
boot();
