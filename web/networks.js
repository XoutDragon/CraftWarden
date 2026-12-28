// Networks of several worlds: their page, adding and removing worlds, the
// in-game menu and updating them together. Like app.js it uses only the API.
import { pageBar } from "./bar.js";
import { abilities } from "./motd.js";
import { worldUpload } from "./worldupload.js";

export function networkUI({ home, motd, $, el, api, can, toast, confirmAction, onDialogSubmit, plugins, memorySelect, gb,
  stateNames, servers, kinds, current, startServer }) {
  let list = []; // every network, as the last event told
  let selected = ""; // the network whose page is shown
  const names = ["worlds", "console", "manage", "moving", "extensions", "settings"]; // the buttons in the bar
  const showBar = pageBar($("net-bar"));
  let tab = "worlds";
  let logTimer;
  let pluginList = [];
  let computerMB = 0;
  let icons = [""];

  const netStates = { stopped: "Stopped", starting: "Starting", running: "Running", partial: "Partly running",
    stopping: "Stopping", updating: "Updating", installing: "Setting up", failed: "Setup failed", crashed: "Crashed" };
  const dotOf = (state) => (state === "partial" || state === "updating" ? "starting" : state);
  const dot = (state) => el("span", { className: `dot ${dotOf(state)}` });
  const get = (id) => list.find((n) => n.id === id);
  const page = () => get(selected);
  const many = (n) => n && n.worlds.length > 1;
  // Shown as a network: several worlds, or one that was made as a network.
  const grouped = (n) => !!n?.group;
  const button = (textContent, onclick, extra = "") =>
    el("button", { type: "button", className: `btn small ${extra}`, textContent, onclick });
  const count = (n) => (n.worlds.length === 1 ? "1 server" : `${n.worlds.length} servers`);
  const attempt = (fn) => async () => { try { await fn(); } catch (err) { toast(err.message); } };
  const path = (id, more = "") => `/networks/${id}${more}`;

  // The Extensions tab is one, shared with a server's page: it is moved to
  // whichever page is shown.
  let extensionsFor = ""; // the network whose extensions were last opened
  function placeExtensions(on) {
    const panel = $("panel-extensions");
    const home = on ? $("net-panels") : $("panel-settings").parentNode;
    if (panel.parentNode !== home) {
      if (on) home.append(panel);
      else home.insertBefore(panel, $("panel-settings"));
    }
  }

  // split tells servers on their own from networks, for the page of all of them.
  function split(all) {
    const groups = list.filter(grouped);
    const inside = new Set(groups.flatMap((n) => n.worlds.map((w) => w.server)));
    return [all.filter((s) => !inside.has(s.id)), groups.map((n) => ({ n, state: { name: netStates[n.state] ?? n.state, dot: dotOf(n.state) } }))];
  }

  // --- The page ---

  function render() {
    const n = page();
    $("network").hidden = !grouped(n);
    // A network that is down to one world has no page of its own.
    if (selected && list.length && !grouped(n)) {
      const only = n?.worlds[0]?.server;
      selected = "";
      location.replace(only ? `#/${only}/console` : "#/");
      return;
    }
    if (!grouped(n)) { placeExtensions(false); extensionsFor = ""; return; }
    const manage = can("manage");
    home.showNetwork($("net-picture"), n);
    $("net-name").textContent = n.name;
    $("net-version").textContent = `Minecraft ${n.version}, ${count(n)}`;
    $("net-address").textContent = `${location.hostname}:${n.port}`;
    $("net-state").replaceChildren(dot(n.state), netStates[n.state] ?? n.state);
    const busy = ["starting", "stopping", "updating"].includes(n.state);
    // One world has no Velocity: it starts, stops and updates as itself.
    const one = !many(n);
    $("net-start").hidden = !can("control") || n.state === "running" || busy || ["installing", "failed"].includes(n.state);
    $("net-stop").hidden = !can("control") || ["stopped", "updating", "stopping", "installing", "failed", "crashed"].includes(n.state);
    $("net-update").hidden = one || !can("content") || busy;
    $("net-add-world").hidden = $("net-picture-row").hidden = !manage;
    const notice = n.step || n.message;
    $("net-notice").hidden = !notice;
    $("net-notice").textContent = notice;
    $("net-players").textContent = String(n.players.length);
    const over = computerMB && n.memoryMB > computerMB;
    $("net-memory").textContent = `${gb(n.memoryMB)}${computerMB ? ` of ${gb(computerMB)} this computer has` : ""}${over ? " – too much" : ""}`;
    $("net-proxy").textContent = one ? "Comes with the second server" : n.proxy || "Downloads on first start";

    const allowed = (name) => (one && ["manage", "moving", "console", "settings"].includes(name) ? false
      : ["manage", "moving", "settings"].includes(name) ? manage
      : name === "extensions" ? plugins.tab.allowed() : true);
    const shown = names.includes(tab) && allowed(tab) ? tab : "worlds";
    for (const name of names) {
      const button = $(`tab-net-${name}`);
      button.setAttribute("aria-selected", name === shown);
      button.hidden = !allowed(name);
    }
    showBar();
    for (const name of names) {
      if (name !== "extensions") $(`panel-net-${name}`).hidden = name !== shown;
    }
    placeExtensions(true);
    $("panel-extensions").hidden = shown !== "extensions";
    if (shown !== "extensions") extensionsFor = "";
    else {
      const start = { id: n.worlds[0].server };
      if (extensionsFor !== start.id) {
        extensionsFor = start.id;
        plugins.tab.open(start);
      } else plugins.tab.update(start);
    }
    renderTiles(n);
    renderWorlds(n);
    renderMoving(n);
    if (shown === "console" && !logTimer) loadLog();
    if (shown === "settings") motd.preview($("net-listing"), listed(n));
    const settings = $("panel-net-settings");
    if (settings.dataset.for !== n.id) {
      settings.dataset.for = n.id;
      settings.elements.name.value = n.name;
      settings.elements.port.value = n.port;
      settings.querySelector("[role=status]").textContent = "";
    }
  }

  // The network as Minecraft's list has it. Velocity says it has room for 100.
  const listed = (n) => ({
    name: n.name, icon: home.listIcon(n.worlds[0].server, n.id), most: 100, code: n.motd || n.name, can: abilities.any,
    async save(motd) {
      const { shown } = await api("PUT", path(n.id, "/motd"), { motd });
      if (shown) return "Saved. Players see it now.";
      return n.state === "stopped" ? "Saved." : "Saved. Restart the network to show it.";
    },
  });
  $("net-edit-motd").onclick = () => motd.open(listed(page()));

  function renderTiles(n) {
    const all = servers();
    home.serverCards($("net-tiles"), n.worlds.map((w) => all.find((s) => s.id === w.server)).filter(Boolean));
    const warnings = n.worlds.flatMap((w) => w.warnings.map((text) => `${w.name}: ${text}`));
    $("net-warnings").hidden = !warnings.length;
    $("net-warnings").replaceChildren(...warnings.map((textContent) => el("li", { textContent })));
  }

  let drawnWorlds = "";
  function renderWorlds(n) {
    const key = JSON.stringify([n.id, n.worlds, can("manage")]);
    if (key === drawnWorlds) return;
    drawnWorlds = key;
    $("net-worlds").replaceChildren(...n.worlds.map((w, i) => {
      const what = el("div", { className: "what" },
        el("a", { href: `#/${w.server}/console` }, `${w.icon} ${w.title}`.trim()),
        el("small", { textContent: [stateNames[w.state] ?? w.state, w.short && `/server ${w.short}`, w.title !== w.name && w.name,
          `${w.players.length} online`, many(n) && i === 0 ? "starting world" : ""].filter(Boolean).join(" · ") }),
        ...w.warnings.map((text) => el("small", { className: "problem", textContent: text })));
      const buttons = !can("manage") ? [] : [
        ...(i > 0 ? [button("Move up", attempt(async () => {
          const order = n.worlds.map((x) => x.server);
          [order[i - 1], order[i]] = [order[i], order[i - 1]];
          await api("PATCH", path(n.id), { order });
        }))] : []),
        ...(many(n) ? [button("Edit", () => editWorld(n, w)), button("Remove", () => removeWorld(n, w), "danger")] : []),
      ];
      return el("li", {}, what, el("div", { className: "row-buttons" }, ...buttons));
    }));
  }

  function preview(n) {
    const form = $("panel-net-moving");
    const box = form.querySelector(".menu-preview");
    box.querySelector("strong").textContent = form.elements.title.value;
    box.querySelector("p").textContent = form.elements.text.value;
    box.querySelector("ul").replaceChildren(...n.worlds.map((w) => el("li", { textContent: `${w.icon} ${w.title}`.trim() })));
  }

  function renderMoving(n) {
    const form = $("panel-net-moving");
    $("net-example").textContent = `/server ${n.worlds[1]?.short ?? "name"}`;
    $("net-no-menu").hidden = n.menuAvailable;
    $("net-menu").hidden = !n.menuAvailable;
    const key = JSON.stringify([n.id, n.menu]);
    if (form.dataset.for !== key) {
      form.dataset.for = key;
      form.elements.enabled.checked = n.menu.enabled;
      form.elements.title.value = n.menu.title;
      form.elements.text.value = n.menu.text;
    }
    preview(n);
  }

  async function loadLog() {
    clearTimeout(logTimer);
    logTimer = undefined;
    const n = page();
    if (!many(n) || tab !== "console") return;
    logTimer = setTimeout(loadLog, 2000);
    try {
      const lines = await api("GET", path(n.id, "/console"));
      const log = $("net-log");
      const bottom = log.scrollHeight - log.scrollTop - log.clientHeight < 30;
      log.textContent = lines.join("\n") || "Nothing yet. Velocity starts with the network.";
      if (bottom) log.scrollTop = log.scrollHeight;
    } catch (err) { $("net-log").textContent = err.message; }
  }

  for (const name of names) {
    $(`tab-net-${name}`).onclick = () => {
      location.hash = `#/net-${selected}${name === "worlds" ? "" : `/${name}`}`;
    };
  }
  $("net-change-picture").onclick = () => home.chooseForNetwork(page());
  // One world has no Velocity: it starts and stops as itself.
  const power = (n, verb) => attempt(() => api("POST", many(n) ? path(n.id, `/${verb}`) : `/servers/${n.worlds[0].server}/${verb}`))();
  function start(n) {
    if (many(n)) return power(n, "start");
    startServer(n.worlds[0].server);
  }
  function stop(n, verb, name) {
    const playing = n.players.length;
    if (!playing) return power(n, name);
    confirmAction({
      title: `${verb} with ${playing === 1 ? "1 player" : `${playing} players`} online?`,
      body: "Every server in the network stops, and whoever is playing is disconnected. The worlds are saved first.",
      button: `${verb} network`, run: () => power(n, name) });
  }
  const remove = (n) => confirmAction({
    title: `Delete ${n.name}?`, button: "Delete network", type: n.name,
    body: `${n.worlds.length === 1 ? "Its server moves" : `All ${n.worlds.length} of its servers move`} to the panel's data/trash folder, with their worlds: ${
      n.worlds.map((w) => w.name).join(", ")}. You can get them back from there by hand. Backups stay in data/backups.`,
    run: () => api("DELETE", path(n.id)) });
  const worldsOf = (n) => n?.worlds.map((w) => w.server) ?? [];
  // What a network's card offers. What can't be done now says why.
  function menu(id) {
    const n = get(id), items = [];
    const down = ["stopped", "crashed", "failed"].includes(n.state), busy = ["starting", "stopping", "updating", "installing"].includes(n.state);
    if (can("control", ...worldsOf(n))) {
      items.push({ text: "Start", run: () => start(n), off: n.state === "failed" ? "Setup failed" : n.state === "running" ? "Already on" : busy ? "Busy" : "" },
        { text: "Restart", run: () => stop(n, "Restart", "restart"), off: n.state === "running" ? "" : "Not running" },
        { text: "Stop", run: () => stop(n, "Stop", "stop"), off: down ? "Not running" : ["stopping", "updating", "installing"].includes(n.state) ? "Busy" : "" });
    }
    if (can("manage")) items.push({ text: "Delete…", danger: true, run: () => remove(n), off: down ? "" : "Stop it first" });
    return items;
  }
  $("net-delete").onclick = () => remove(page());
  $("net-start").onclick = () => start(page());
  $("net-stop").onclick = () => stop(page(), "Stop", "stop");
  $("net-address").onclick = attempt(async () => {
    const address = $("net-address").textContent;
    if (!navigator.clipboard) return toast(`The address is ${address}`);
    await navigator.clipboard.writeText(address);
    toast("Address copied.");
  });
  $("panel-net-moving").oninput = () => preview(page());
  $("panel-net-moving").onsubmit = async (e) => {
    e.preventDefault();
    const form = e.target, status = form.querySelector("[role=status]");
    try {
      await api("PUT", path(selected, "/menu"), {
        enabled: form.elements.enabled.checked, title: form.elements.title.value, text: form.elements.text.value });
      status.textContent = "Saved. Restart the worlds to show it.";
    } catch (err) { status.textContent = err.message; }
  };
  $("panel-net-settings").onsubmit = async (e) => {
    e.preventDefault();
    const form = e.target, status = form.querySelector("[role=status]");
    try {
      await api("PATCH", path(selected), { name: form.elements.name.value, port: Number(form.elements.port.value) });
      status.textContent = "Saved.";
    } catch (err) { status.textContent = err.message; }
  };
  $("net-proxy-update").onclick = attempt(async () => {
    await api("POST", path(selected, "/velocity"));
    toast("Looking for a newer Velocity.");
  });
  $("net-secret").onclick = () => confirmAction({
    title: "Make a new secret?", body: "The worlds get it when they next start. Backups made before keep the old one, which is never used again.",
    button: "Make new secret", run: () => api("POST", path(selected, "/secret")) });

  // --- A world's name, and removing it ---

  function editWorld(n, w) {
    const d = $("world-edit-dialog"), form = d.querySelector("form");
    d.querySelector("h2").textContent = `${w.name} in the menu`;
    form.elements.short.value = w.short;
    form.elements.title.value = w.title;
    form.elements.icon.replaceChildren(...icons.map((i) => el("option", { value: i, textContent: i || "None", selected: i === w.icon })));
    onDialogSubmit(d, () => api("PATCH", path(n.id, `/worlds/${w.server}`), {
      short: form.elements.short.value, title: form.elements.title.value, icon: form.elements.icon.value }));
    d.showModal();
  }

  function removeWorld(n, w) {
    const d = $("world-remove-dialog");
    d.querySelector("h2").textContent = `Remove ${w.name} from ${n.name}?`;
    const boxes = pluginList.map((p) => el("label", { className: "check" },
      el("input", { type: "checkbox", value: p.plugin }), ` ${p.name}`));
    $("world-copy").hidden = !boxes.length;
    $("world-copy").querySelector("div").replaceChildren(...boxes);
    onDialogSubmit(d, async () => {
      const copy = [...$("world-copy").querySelectorAll("input:checked")].map((i) => i.value);
      await api("DELETE", path(n.id, `/worlds/${w.server}${copy.length ? `?copy=${copy.join(",")}` : ""}`));
    });
    d.showModal();
  }

  // --- Adding a world ---

  const dialog = $("world-dialog"), form = dialog.querySelector("form");
  const submit = form.querySelector(".btn.primary");
  let target = ""; // the network being added to
  let upload = null; // what has been uploaded
  let change = null; // what adding would change
  let request = 0;

  const fail = (text) => {
    const error = form.querySelector(".error");
    error.textContent = text;
    error.hidden = !text;
  };

  const from = () => form.elements.from.value;

  async function showPreview() {
    const mine = ++request;
    const fromServer = from() === "server";
    const server = fromServer ? $("world-server").value : "";
    change = null;
    try {
      const p = await api("GET", path(target, `/join${server ? `?server=${server}` : ""}`));
      if (mine !== request) return;
      change = p;
      $("world-changes").replaceChildren(...p.changes.map((text) => el("li", { textContent: text })));
      $("world-problem").hidden = !p.problem;
      $("world-problem").textContent = p.problem;
      const rows = [];
      if (p.shared.length) {
        rows.push(el("label", { className: "check" }, el("input", { type: "checkbox", id: "world-agree" }),
          ` The network's plugins will cover this world too, with their permissions: ${p.shared.join(", ")}`));
      }
      if (p.both.length) rows.push(el("p", { className: "notice", textContent: `The network's settings win for ${p.both.join(", ")}. The world's own go to the trash.` }));
      for (const id of p.joining) {
        rows.push(el("label", { className: "field" }, el("span", { textContent: `Plugin ${id}, which only this world has` }),
          el("select", { name: `plugin:${id}` }, el("option", { value: "aside", textContent: "Set it aside" }),
            el("option", { value: "add", textContent: "Add it to the whole network, with its settings" }))));
      }
      $("world-plugins").replaceChildren(...rows);
      ready();
    } catch (err) { fail(err.message); }
  }

  function ready() {
    submit.disabled = from() === "server" ? !$("world-server").value || !!change?.problem
      : from() === "upload" && !upload;
  }

  function source() {
    $("world-upload").hidden = from() !== "upload";
    $("world-existing").hidden = from() !== "server";
    $("world-details").hidden = from() === "server" || (from() === "upload" && !upload);
    fail("");
    showPreview();
    ready();
  }
  for (const radio of form.elements.from) radio.onchange = source;
  $("world-server").onchange = () => { showPreview(); ready(); };

  async function addWorld(n) {
    if (!n) return;
    target = n.id;
    form.reset();
    uploads.forget();
    upload = null;
    fail("");
    $("world-found").hidden = true;
    $("world-progress").textContent = "";
    $("world-name").value = `${n.name} ${n.worlds.length + 1}`.slice(0, 40);
    $("world-cant").hidden = !n.cantLink;
    $("world-cant").textContent = n.cantLink;
    $("world-body").hidden = !!n.cantLink;
    submit.hidden = !!n.cantLink;
    const inNetwork = new Set(list.filter(many).flatMap((x) => x.worlds.map((w) => w.server)));
    const mine = new Set(n.worlds.map((w) => w.server));
    const others = servers().filter((s) => !mine.has(s.id) && !inNetwork.has(s.id) && ["paper", "fabric"].includes(s.kind));
    $("world-server").replaceChildren(...others.map((s) => el("option", { value: s.id, textContent: `${s.name} (${s.version})` })));
    form.elements.memory.replaceWith(memorySelect(computerMB, 2048, "memory"));
    onDialogSubmit(dialog, addNow);
    dialog.showModal();
    if (!n.cantLink) source();
  }
  $("net-add-world").onclick = () => addWorld(page());

  // --- Creating a network ---

  async function fillCreate() {
    const d = $("create-network"), f = d.querySelector("form");
    const go = f.querySelector(".btn.primary"), error = f.querySelector(".error");
    f.reset();
    let asked = 0;
    const versions = async () => {
      const mine = ++asked;
      go.disabled = true;
      f.elements.version.replaceChildren();
      try {
        const list = await api("GET", `/versions?kind=${f.elements.kind.value}`);
        if (mine !== asked) return;
        f.elements.version.replaceChildren(...list.map((v, i) => el("option", { value: v, textContent: i ? v : `${v} (newest)` })));
        go.disabled = false;
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      }
    };
    for (const radio of f.elements.kind) radio.onchange = versions;
    if (!computerMB) computerMB = (await api("GET", "/system").catch(() => ({}))).memoryMB ?? 0;
    f.elements.memory.replaceWith(memorySelect(computerMB, 2048, "memory"));
    onDialogSubmit(d, async () => {
      const s = await api("POST", "/networks", { name: f.elements.name.value, world: {
        name: f.elements.world.value, kind: f.elements.kind.value, version: f.elements.version.value,
        memoryMB: Number(f.elements.memory.value), eula: f.elements.eula.checked } });
      // Its page is shown once the list has it.
      await until(() => get(s.network));
      location.hash = `#/net-${s.network}`;
    });
    versions();
    return true;
  }

  // --- Uploading ---

  function found(view) {
    upload = view;
    $("world-found").hidden = false;
    $("world-details").hidden = from() !== "upload";
    $("world-which").replaceChildren(...view.worlds.map((w, i) => el("option", { value: i, textContent: w.name || w.path || "The uploaded world" })));
    chooseWorld();
    ready();
  }

  function chooseWorld() {
    const w = upload.worlds[$("world-which").value];
    const n = get(target);
    $("world-about").textContent = [w.version ? `Saved by Minecraft ${w.version}.` : "Saved by an old Minecraft.",
      n && w.version !== n.version ? `It is converted to ${n.version} when it first starts, and can't go back.` : "", w.owner].filter(Boolean).join(" ");
    $("world-packs").hidden = !w.dataPacks.length;
    $("world-packs").querySelector("div").replaceChildren(...w.dataPacks.map((p) =>
      el("label", { className: "check" }, el("input", { type: "checkbox", checked: true, value: p }), ` ${p}`)));
    $("world-name").value = w.name || n?.name && `${n.name} 2`;
  }
  $("world-which").onchange = chooseWorld;

  const uploads = worldUpload({
    drop: $("world-drop"), pickZip: $("world-pick-zip"), pickFolder: $("world-pick-folder"),
    zip: $("world-zip"), folder: $("world-folder"),
    started() {
      upload = null;
      fail("");
      $("world-found").hidden = true;
      ready();
    },
    progress: (text) => { $("world-progress").textContent = text; },
    found, failed: fail,
  });

  async function until(done) {
    for (let i = 0; i < 600; i++) {
      if (done()) return;
      await new Promise((r) => setTimeout(r, 200));
    }
    throw new Error("It did not stop in time. Try again when it has.");
  }

  // stopFirst stops what has to be stopped, after asking.
  async function stopFirst(n) {
    const up = (s) => !["stopped", "crashed", "failed", "installing"].includes(s);
    const adding = from() === "server" ? $("world-server").value : "";
    const running = [n.worlds.length === 1 ? n.worlds[0].server : "", adding]
      .map((id) => servers().find((s) => s.id === id)).filter((s) => s && up(s.state));
    const network = n.worlds.length > 1 && n.state !== "stopped";
    if (!running.length && !network) return;
    const what = network ? "the network" : running.map((s) => s.name).join(" and ");
    if (!window.confirm(`This stops ${what}, and anyone online is disconnected. Start it again afterwards. Stop it now?`)) {
      throw new Error("Nothing was changed.");
    }
    if (network) {
      await api("POST", path(n.id, "/stop"));
      // Velocity is what has to be down; give the page a moment to hear.
      await until(() => ["stopped", "partial"].includes(get(n.id)?.state));
    }
    for (const s of running) {
      await api("POST", `/servers/${s.id}/stop`);
      await until(() => !up(servers().find((x) => x.id === s.id)?.state));
    }
  }

  const addNow = async () => {
    const n = get(target);
    const agree = $("world-agree");
    if (agree && !agree.checked) throw new Error("Tick that the network's plugins will cover this world.");
    const body = { agreed: change?.shared ?? [], plugins: {} };
    for (const s of $("world-plugins").querySelectorAll("select")) body.plugins[s.name.slice("plugin:".length)] = s.value;
    if (from() === "server") body.server = $("world-server").value;
    else {
      if (!$("world-eula").checked) throw new Error("Accept the Minecraft EULA to add a world.");
      const world = { name: $("world-name").value, kind: $("world-kind").value,
        memoryMB: Number(form.elements.memory.value), eula: true };
      if (from() === "new") body.create = world;
      else {
        body.upload = { ...world, uploadId: upload.uploadId, world: upload.worlds[$("world-which").value].path,
          skipPacks: [...$("world-packs").querySelectorAll("input:not(:checked)")].map((i) => i.value) };
      }
    }
    await stopFirst(n);
    await api("POST", path(n.id, "/worlds"), body);
    location.hash = `#/net-${n.id}`;
  };

  // --- Updating together ---

  async function openUpdate() {
    const n = page();
    const d = $("net-update-dialog"), go = d.querySelector(".btn.primary");
    let check = null;
    $("net-update-worlds").replaceChildren();
    $("net-update-status").textContent = "Looking for the newest version every world is ready for…";
    onDialogSubmit(d, async () => {
      const worlds = check.worlds.map((w) => ({
        server: w.server,
        disable: [...$("net-update-worlds").querySelectorAll(`input[data-server="${w.server}"][data-do="disable"]:checked`)].map((i) => i.value),
        keep: [...$("net-update-worlds").querySelectorAll(`input[data-server="${w.server}"][data-do="keep"]:checked`)].map((i) => i.value),
      }));
      await api("POST", path(n.id, "/updates"), { version: check.version, worlds });
    });
    go.disabled = true;
    d.showModal();
    try {
      check = await api("POST", path(n.id, "/updates/check"), {});
      $("net-update-status").textContent = [`Minecraft ${check.current} to ${check.version}.`, ...check.holding].join(" ");
      $("net-update-worlds").replaceChildren(...check.worlds.map((w) => el("fieldset", {}, el("legend", { textContent: w.name }),
        ...(!w.error && !w.warnings.length && w.items.every((i) => i.status === "unchanged")
          ? [el("p", { className: "hint", textContent: "Only the server program changes." })] : []),
        ...(w.error ? [el("p", { className: "error", textContent: w.error })] : []),
        ...w.items.filter((i) => i.status !== "unchanged").map((i) => {
          if (i.status !== "missing") return el("p", { textContent: `${i.name}: ${i.newVersion || i.status}` });
          const box = el("input", { type: "checkbox", value: i.file });
          box.dataset.server = w.server;
          box.dataset.do = i.mayKeep ? "keep" : "disable";
          box.onchange = enable;
          return el("label", { className: "check" }, box,
            ` ${i.mayKeep ? "Keep" : "Turn off"} ${i.name}, which has no version for it${i.note ? `. ${i.note}` : ""}`);
        }),
        ...w.warnings.map((text) => el("p", { className: "hint", textContent: text })))));
      enable();
    } catch (err) {
      $("net-update-status").textContent = "";
      const error = d.querySelector(".error");
      error.textContent = err.message;
      error.hidden = false;
    }
    function enable() {
      go.disabled = !check || check.worlds.some((w) => w.error)
        || [...$("net-update-worlds").querySelectorAll("input")].some((i) => !i.checked);
    }
  }
  $("net-update").onclick = openUpdate;

  return {
    split,
    render,
    fillCreate,
    addWorld: (n) => addWorld(n),
    set(next) {
      list = next;
    },
    // plugins keeps the network's list, for adding and removing worlds.
    plugins(next) {
      pluginList = next;
    },
    open(id, named) {
      if (id !== selected) { drawnWorlds = ""; extensionsFor = ""; }
      tab = names.includes(named) ? named : "worlds";
      selected = id;
      if (!id) $("network").hidden = true;
      if (!icons[1]) api("GET", "/menu-icons").then((x) => { icons = x; }).catch(() => {});
      if (!computerMB) api("GET", "/system").then((x) => { computerMB = x.memoryMB; }).catch(() => {});
    },
    // watched is the server whose plugins a network's page shows.
    watched: () => get(selected)?.worlds[0]?.server ?? "",
    shown: () => !!selected,
    name: (id) => get(id)?.name,
    shownServers: () => worldsOf(page()),
    selected: () => selected,
    menu,
    title: () => page()?.name ?? "",
    of: (server) => list.find((n) => many(n) && n.worlds.some((w) => w.server === server)),
    groupOf: (server) => list.find((n) => grouped(n) && n.worlds.some((w) => w.server === server)),
    ofOne: (server) => list.find((n) => n.worlds.some((w) => w.server === server)),
  };
}
