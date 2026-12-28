// The Extensions tab: CraftWarden plugins, which the panel calls extensions to
// keep them apart from the plugins inside Minecraft. They are listed at one
// side, with the chosen one's page at the other. Like app.js it uses only the
// API. A plugin sends a description of its page, never HTML, and everything in
// it is written with textContent.

const powers = {
  view: "Read this server, its players and its console",
  message: "Show text to players",
  control: "Start, stop and restart the server, and make backups",
  command: "Run any console command, with an operator's power",
  content: "Check for updates and carry them out",
  files: "Read this server's files, such as its worlds",
  site: "Show pages it makes, such as a map, to people who may open its tab, and to anyone with a link if you turn that on",
};
const states = {
  running: "Running", starting: "Starting", off: "Turned off", approval: "Waiting for you", failed: "Stopped working",
};

export function pluginUI({ $, el, api, can, toast, confirmAction }) {
  let serverID = "";
  let list = []; // the server's plugins, as the last event told
  let listed = false; // whether that event has arrived
  let wanted = ""; // the one the address names
  let opened = ""; // the server and plugin whose page was last loaded
  let drawn = ""; // what the list and heading were last drawn from
  let shown = null; // the server
  let official = []; // the plugins that come with CraftWarden, for an admin
  let stored = []; // the programs the panel has, for an admin
  const pages = new Map(); // plugin id → its drawn page

  const base = (server) => `/servers/${server}/plugins`;
  // The Extensions tab is on a server's page and on a network's, so links stay
  // on the one shown.
  const address = (plugin) => `#/${location.hash.split("/")[1]}/extensions${plugin ? `/${plugin}` : ""}`;
  const button = (textContent, onclick, extra = "") =>
    el("button", { type: "button", className: `btn small ${extra}`, textContent, onclick });
  const attempt = (fn) => async (e) => {
    const b = e?.currentTarget;
    if (b) b.disabled = true;
    try { await fn(); } catch (err) { toast(err.message); }
    if (b) b.disabled = false;
  };

  // --- Pages ---

  function makePage(id) {
    const panel = el("div", { className: "plugin", hidden: true });
    $("extension-pages").append(panel);

    const state = { server: "", view: "", changed: 0, state: "", request: 0, dirty: false, drawn: "" };
    let parts = []; // what is drawn: each block as JSON, and its node
    const entry = () => list.find((p) => p.plugin === id);
    const path = () => `${base(state.server)}/${id}`;

    const stale = el("p", { className: "notice", hidden: true }, "This page has changed. ",
      el("button", { type: "button", className: "link", textContent: "Load it again", onclick: () => load(true) }),
      " to see it, which clears what you have typed.");
    const views = el("div", { className: "views" });
    const body = el("div", { className: "blocks" });
    panel.append(stale, views, body);

    // What was typed is only lost when its form is another one now.
    const keepsTyped = (page) => !state.dirty || JSON.stringify(page.blocks.filter((b) => b.type === "form")) ===
      JSON.stringify(parts.map((p) => JSON.parse(p.key)).filter((b) => b.type === "form"));

    async function load(discard) {
      const mine = ++state.request, server = state.server;
      try {
        const page = await api("GET", `${path()}/page?view=${encodeURIComponent(state.view)}`);
        if (mine !== state.request || server !== state.server) return;
        const drawn = JSON.stringify(page);
        // Redrawing what is already there would move the focus.
        if (drawn !== state.drawn || discard) {
          if (!keepsTyped(page) && !discard) { stale.hidden = false; return; }
          draw(page, discard);
        }
        state.drawn = drawn;
      } catch (err) {
        if (mine !== state.request) return;
        // A page that is open stays when it can't be loaded again just now.
        if (parts.length && !discard && (err.status === 429 || err.status >= 500)) {
          setTimeout(() => { if (mine === state.request && !panel.hidden) load(); }, 20_000);
          return;
        }
        state.drawn = "";
        parts = [];
        body.replaceChildren(el("p", { className: "error", textContent: err.message }));
      }
    }

    async function act(action, values) {
      const server = state.server;
      const out = await api("POST", `${base(server)}/${id}/actions/${encodeURIComponent(action)}`, { values, view: state.view });
      if (out.notice) toast(out.notice);
      return server === state.server ? out : {};
    }

    // after a button, what was typed in a form stays; after a form was sent, it
    // is saved and goes.
    function after(out, sent) {
      if (out.error) return;
      if (!sent && state.dirty) {
        if (!out.page) load();
        else if (keepsTyped(out.page)) {
          state.request++;
          draw(out.page);
          state.drawn = "";
        } else stale.hidden = false;
        return;
      }
      state.dirty = false;
      stale.hidden = true;
      if (out.page) {
        state.request++;
        draw(out.page, true);
        state.drawn = "";
      } else load(true);
    }

    function input(f) {
      const name = `plugin-${f.name}`;
      if (f.type === "switch") return el("input", { type: "checkbox", name, role: "switch", checked: f.value === true });
      if (f.type === "choice") {
        return el("select", { name }, ...(f.options ?? []).map((o) =>
          el("option", { value: o.value, textContent: o.label, selected: o.value === f.value })));
      }
      if (f.type === "multiline") return el("textarea", { name, rows: 3, value: String(f.value ?? "") });
      // new-password, so a browser doesn't fill in the password of this panel.
      if (f.type === "secret") {
        return el("input", { name, type: "password", autocomplete: "new-password",
          placeholder: f.set ? "Saved. Type to replace it." : "Not set" });
      }
      return el("input", { name, type: f.type === "number" ? "number" : "text", value: String(f.value ?? ""), autocomplete: "off" });
    }

    function form(block) {
      const fields = block.fields ?? [];
      const inputs = fields.map(input);
      const problem = el("p", { className: "error", role: "alert", hidden: true });
      const rows = fields.map((f, i) => {
        const label = el("span", { textContent: f.label });
        if (f.help) label.append(el("small", { textContent: f.help }));
        return el("label", { className: f.type === "switch" ? "field switch" : "field" }, label, inputs[i]);
      });
      const send = el("button", { className: "btn primary", textContent: block.submit || "Save" });
      const out = el("form", {}, ...rows, problem, el("div", {}, send));
      if (block.text) out.prepend(el("h2", { textContent: block.text }));
      const values = () => Object.fromEntries(fields.flatMap((f, i) => {
        const v = f.type === "switch" ? inputs[i].checked
          : f.type === "number" && inputs[i].value !== "" ? Number(inputs[i].value) : inputs[i].value;
        // A secret left empty stays as it is.
        return f.type === "secret" && v === "" ? [] : [[f.name, v]];
      }));
      const run = async () => {
        const result = await act(block.action, values());
        problem.hidden = true;
        for (const row of rows) row.querySelector(".error")?.remove();
        if (result.error) {
          const i = fields.findIndex((f) => f.name === result.error.field);
          if (i >= 0) rows[i].append(el("small", { className: "error", textContent: result.error.message }));
          else { problem.textContent = result.error.message; problem.hidden = false; }
        }
        after(result, true);
      };
      out.oninput = () => { state.dirty = true; };
      out.onsubmit = async (e) => {
        e.preventDefault();
        if (block.confirm) {
          confirmAction({ title: `${send.textContent}?`, body: block.confirm, button: send.textContent, run });
          return;
        }
        send.disabled = true;
        try { await run(); } catch (err) { problem.textContent = err.message; problem.hidden = false; }
        send.disabled = false;
      };
      return out;
    }

    function rowButton(b) {
      const run = async () => {
        const result = await act(b.action, b.values ?? {});
        if (result.error) throw new Error(result.error.message);
        after(result);
      };
      return button(b.label, b.confirm
        ? () => confirmAction({ title: `${b.label}?`, body: b.confirm, button: b.label, run })
        : attempt(run), b.danger ? "danger" : "");
    }

    function blockNode(b) {
      const heading = b.text ? [el("h2", { textContent: b.text })] : [];
      const empty = () => el("p", { className: "hint", textContent: b.empty || "Nothing here yet." });
      switch (b.type) {
        case "text": return el("p", { className: "words", textContent: b.text ?? "" });
        case "notice": return el("p", { className: `notice words ${b.level}`, textContent: b.text ?? "" });
        case "form": return form(b);
        case "table": {
          if (!b.rows?.length) return el("div", {}, ...heading, empty());
          const buttons = b.rows.some((r) => r.buttons?.length);
          return el("div", { className: "scroll" }, ...heading, el("table", {},
            el("thead", {}, el("tr", {}, ...(b.columns ?? []).map((c) => el("th", { textContent: c })),
              ...(buttons ? [el("th", {})] : []))),
            el("tbody", {}, ...b.rows.map((r) => el("tr", {}, ...r.cells.map((c) => el("td", { textContent: c })),
              ...(buttons ? [el("td", { className: "row-buttons" }, ...(r.buttons ?? []).map(rowButton))] : []))))));
        }
        case "list":
          if (!b.items?.length) return el("div", {}, ...heading, empty());
          return el("div", {}, ...heading, el("ul", {}, ...b.items.map((i) => {
            const title = i.url?.startsWith("https://")
              ? el("a", { href: i.url, target: "_blank", rel: "noopener noreferrer", textContent: i.text })
              : el("strong", { textContent: i.text });
            return el("li", {}, title, ...(i.detail ? [el("small", { className: "words", textContent: i.detail })] : []));
          })));
        case "site": return site(b);
        default: return el("div", {});
      }
    }

    // site is a web page of the extension's own. The answer to its address has
    // a policy that keeps it from using the panel; so does the frame.
    function site(b) {
      const of = b.server || state.server, at = `${base(encodeURIComponent(of))}/${id}/site`;
      const frame = el("iframe", { title: b.text || "Map", hidden: true, allowFullscreen: true });
      frame.setAttribute("sandbox", "allow-scripts");
      const problem = el("p", { className: "hint", textContent: "Loading…" });
      const open = el("a", { className: "btn small", target: "_blank", rel: "noopener", textContent: "Open in a new tab", hidden: true });
      const link = el("input", { readOnly: true, onfocus: (e) => e.target.select() });
      link.setAttribute("aria-label", "Link for anyone");
      const shared = el("input", { type: "checkbox", role: "switch" });
      const sharing = el("div", { className: "sharing", hidden: true },
        el("label", { className: "field switch" }, el("span", { textContent: "Anyone with the link can see it" },
          el("small", { textContent: "Off, only people with an account here who may open this tab see it. Turning it off ends the link for good." })), shared),
        el("div", { className: "link-row", hidden: true }, link, button("Copy link", attempt(async () => {
          link.select();
          await navigator.clipboard?.writeText(link.value);
          toast(navigator.clipboard ? "Link copied" : "Press Ctrl+C to copy the link");
        }))));
      const show = (s) => {
        // The same address would load it again.
        if (frame.getAttribute("src") !== s.url) frame.src = s.url;
        open.href = s.url;
        problem.hidden = true;
        frame.hidden = open.hidden = false;
        sharing.hidden = !can("manage");
        shared.checked = !!s.link;
        link.value = s.link ? location.origin + s.link : "";
        sharing.lastChild.hidden = !s.link;
      };
      const fetchSite = () => api("GET", at).then(show, (err) => { problem.textContent = err.message; });
      const share = async (on) => {
        try {
          await api("PUT", at, { shared: on });
          await fetchSite();
        } catch (err) { shared.checked = !on; throw err; }
      };
      shared.onchange = () => {
        if (!shared.checked) { share(false).catch((err) => toast(err.message)); return; }
        shared.checked = false;
        confirmAction({ title: "Let anyone with the link see it?", button: "Turn on",
          body: "They need no account. A map shows everything that is built, and so where players live.",
          run: () => share(true) });
      };
      void fetchSite();
      return el("div", { className: "site" }, ...(b.text ? [el("h2", { textContent: b.text })] : []), problem, frame,
        el("div", {}, open), sharing);
    }

    // draw puts a page in place. What stays the same keeps its node, and so
    // what was typed in it; moving a frame would load it again. With fresh, only
    // frames are kept.
    function draw(page, fresh) {
      if (fresh) state.dirty = false;
      stale.hidden = true;
      const known = page.views ?? [];
      if (known.some((v) => v.id === page.view)) state.view = page.view;
      else if (known.length && !known.some((v) => v.id === state.view)) state.view = known[0].id;
      views.hidden = !known.length;
      views.replaceChildren(...known.map((v) => {
        const b = button(v.name, () => { state.view = v.id; load(true); });
        b.setAttribute("aria-pressed", v.id === state.view);
        return b;
      }));
      const next = [];
      let from = 0;
      if (!parts.length) body.replaceChildren();
      for (const b of page.blocks) {
        const key = JSON.stringify(b);
        const at = fresh && b.type !== "site" ? -1 : parts.findIndex((p, i) => i >= from && p.key === key);
        if (at < 0) {
          const node = blockNode(b);
          body.insertBefore(node, parts[from]?.node ?? null);
          next.push({ key, node });
          continue;
        }
        while (from < at) parts[from++].node.remove();
        next.push(parts[from++]);
      }
      while (from < parts.length) parts[from++].node.remove();
      parts = next;
    }

    const show = (server) => {
      const e = entry();
      if (server.id !== state.server) {
        Object.assign(state, { server: server.id, view: "", drawn: "", dirty: false });
        views.replaceChildren();
        parts = [];
        body.replaceChildren(el("p", { className: "hint", textContent: "Loading…" }));
      }
      state.changed = e.changed;
      state.state = e.state;
      load(false);
    };

    return {
      panel,
      open: show,
      update: () => {
        const e = entry();
        if (e.changed === state.changed && e.state === state.state) return;
        state.changed = e.changed;
        state.state = e.state;
        load(false);
      },
    };
  }

  // --- The list and the chosen one ---

  // The first is chosen only when none is named: never in place of another, as
  // the buttons would then act on one the person did not pick.
  const chosenEntry = () => (wanted ? list.find((p) => p.plugin === wanted) : list[0]);

  function render() {
    const p = chosenEntry();
    // Kept, so that removing it elsewhere doesn't move on to another.
    if (p) wanted = p.plugin;
    const key = JSON.stringify([serverID, listed, p?.plugin,
      list.map((x) => [x.plugin, x.name, x.version, x.enabled, x.state, x.problem, x.permissions])]);
    if (key !== drawn) {
      drawn = key;
      drawList(p);
      drawHead(p);
    }
    drawReady();
    $("add-plugin").hidden = !can("manage");
    $("extension-none").hidden = !listed || list.length > 0;
    $("extension-blank").hidden = !listed || !!p?.page || (!p && !list.length);
    $("extension-blank").textContent = !p ? "That extension isn't on this server."
      : p.state === "running" ? "It has no page of its own." : "Its page shows here when it is running.";

    for (const [id, page] of pages) {
      if (!list.some((x) => x.plugin === id && x.page)) {
        page.panel.remove();
        pages.delete(id);
      } else page.panel.hidden = id !== p?.plugin;
    }
    if (!p?.page) { opened = ""; return; }
    if (!pages.has(p.plugin)) pages.set(p.plugin, makePage(p.plugin));
    const page = pages.get(p.plugin);
    page.panel.hidden = false;
    if (opened !== `${serverID}/${p.plugin}`) {
      opened = `${serverID}/${p.plugin}`;
      page.open(shown);
    } else page.update();
  }

  // --- What comes with CraftWarden ---

  // add takes the stored program when it is this one, or when this build has no
  // other; otherwise it asks for the official one.
  const storedInstead = (o) => stored.find((p) => p.id === o.id && (p.version === o.version || o.problem));

  async function loadOfficial() {
    if (!can("manage")) return;
    try {
      [official, stored] = await Promise.all([api("GET", "/plugins/official"), api("GET", "/plugins")]);
    } catch (err) { return toast(err.message); }
    readyDrawn = "";
    drawReady();
  }

  let readyDrawn = "";
  function drawReady() {
    const here = new Set(list.map((p) => p.plugin));
    const missing = can("manage") && listed ? official.filter((o) => !here.has(o.id)) : [];
    $("extension-ready").hidden = !missing.length;
    const key = JSON.stringify([serverID, missing]);
    if (key === readyDrawn) return; // redrawing would move the focus
    readyDrawn = key;
    $("extension-official").replaceChildren(...missing.map((o) => {
      const why = !storedInstead(o) && o.problem;
      const add = button("Add", attempt(() => addOfficial(o)));
      add.disabled = !!why;
      add.setAttribute("aria-label", `Add ${o.name}`);
      return el("li", {}, el("strong", { textContent: o.name }),
        el("small", { textContent: why || o.description }), add);
    }));
  }

  // addOfficial opens the dialog at what the admin agrees to.
  async function addOfficial(o) {
    const server = adding = serverID, mine = ++request;
    stored = await api("GET", "/plugins");
    const has = storedInstead(o);
    const plugin = has ? { ...has, stored: true } : await api("POST", "/plugins/fetch", { id: o.id });
    if (mine !== request || server !== serverID) return;
    dialog.showModal();
    confirm(plugin);
  }

  function drawList(chosen) {
    if (!list.length) {
      $("extension-list").replaceChildren(el("li", { className: "none",
        textContent: listed ? "None on this server." : "Loading…" }));
      return;
    }
    $("extension-list").replaceChildren(...list.map((p) => {
      const link = el("a", { href: address(p.plugin) },
        el("strong", { textContent: p.name }),
        el("small", { className: p.problem ? "problem" : "", textContent: states[p.state] ?? p.state }));
      if (p === chosen) link.setAttribute("aria-current", "true");
      return el("li", {}, link);
    }));
  }

  function drawHead(p) {
    const head = $("extension-head");
    head.hidden = !p;
    if (!p) return head.replaceChildren();
    const what = el("div", { className: "what" }, el("h2", { textContent: p.name }),
      el("small", { textContent: `${states[p.state] ?? p.state}, version ${p.version}` }));
    if (p.problem) what.append(el("small", { className: "problem", textContent: p.problem }));
    head.replaceChildren(what, ...(can("manage") ? [el("div", { className: "row-buttons" }, ...manage(p))] : []));
  }

  function manage(p) {
    const server = serverID, path = `${base(server)}/${p.plugin}`;
    const buttons = [];
    if (p.state === "approval") buttons.push(button("Review", () => review(server, p), "primary"));
    else buttons.push(button(p.enabled ? "Turn off" : "Turn on",
      attempt(() => api("PATCH", path, { enabled: !p.enabled }))));
    if (p.state === "failed" && p.enabled) buttons.push(button("Try again", attempt(() => api("PATCH", path, { enabled: true }))));
    buttons.push(button("Log", attempt(() => showLog(p))));
    buttons.push(button("Remove", () => confirmAction({
      title: `Remove ${p.name} from this server?`,
      body: "Its settings for this server move to CraftWarden's trash. Removing it from its last server also removes the extension and what it saved.",
      button: "Remove",
      run: async () => {
        await api("DELETE", path);
        loadOfficial(); // removing the last one drops the program
        if (server !== serverID) return;
        wanted = "";
        opened = drawn = "";
        if (location.hash === address()) render();
        else location.hash = address();
      },
    }), "danger"));
    return buttons;
  }

  async function showLog(p) {
    const lines = await api("GET", `/plugins/${p.plugin}/log`);
    const d = $("plugin-log-dialog");
    d.querySelector("h2").textContent = `Log of ${p.name}`;
    d.querySelector("pre").textContent = lines.join("\n") || "Nothing has been written.";
    d.showModal();
  }

  // --- Adding in a dialog ---

  const dialog = $("plugin-dialog");
  let chosen = null; // what the second step would add
  let adding = ""; // the server it would be added to
  let request = 0;

  function step(second) {
    $("plugin-choose").hidden = second;
    $("plugin-confirm").hidden = !second;
    $("plugin-add-button").hidden = !second;
    dialog.querySelector(".error").hidden = true;
  }

  function fail(err) {
    const error = dialog.querySelector(".error");
    error.textContent = err.message;
    error.hidden = false;
  }

  // confirm shows what an admin agrees to.
  function confirm(plugin) {
    chosen = plugin;
    step(true);
    $("plugin-title").textContent = `Add ${plugin.name} ${plugin.version}?`;
    $("plugin-about").textContent = [plugin.description && plugin.description.replace(/\.?$/, "."), plugin.author && `By ${plugin.author}.`]
      .filter(Boolean).join(" ");
    $("plugin-powers").replaceChildren(...(plugin.permissions.length
      ? plugin.permissions.map((p) => el("li", { textContent: powers[p] ?? p }))
      : [el("li", { textContent: "Nothing on this server." })]));
    const others = (plugin.affects ?? []).filter((s) => s.id !== adding).map((s) => s.name);
    const old = plugin.replaces;
    const notes = [];
    if (old) notes.push(`This replaces ${old.name} ${old.version}, which is stored here. Its settings, saved data and approval carry over.`);
    if (others.length) notes.push(`This also replaces the program for ${others.join(", ")}.`);
    if (old) notes.push("A server waits for your agreement if it asks for more than before.");
    $("plugin-affects").hidden = !notes.length;
    $("plugin-affects").textContent = notes.join(" ");
  }

  const pick = (name, detail, onclick) => el("li", {}, el("button", { type: "button", onclick },
    el("strong", { textContent: name }), el("small", { textContent: detail })));

  async function openAdd() {
    const server = adding = serverID, mine = ++request;
    chosen = null;
    step(false);
    $("plugin-title").textContent = "Add an extension";
    $("plugin-file").value = "";
    $("plugin-picks").replaceChildren(el("li", { className: "none", textContent: "Loading…" }));
    $("plugin-add-button").textContent = "Add";
    dialog.showModal();
    try {
      const [stored, offered] = await Promise.all([api("GET", "/plugins"), api("GET", "/plugins/official")]);
      if (mine !== request || server !== adding) return;
      const here = new Set(list.map((p) => p.plugin));
      const picks = stored.filter((p) => !here.has(p.id)).map((p) =>
        pick(p.name, p.description || `Version ${p.version}`, () => confirm({ ...p, stored: true })));
      for (const o of offered) {
        const has = stored.find((p) => p.id === o.id);
        if (has?.version === o.version || (has && o.problem)) continue;
        if (o.problem) {
          const no = pick(o.name, o.problem);
          no.firstChild.disabled = true;
          picks.push(no);
          continue;
        }
        picks.push(pick(has ? `Update ${o.name} to ${o.version}` : o.name, o.description, async () => {
          try {
            $("plugin-picks").replaceChildren(el("li", { className: "none", textContent: "Getting it ready…" }));
            const up = await api("POST", "/plugins/fetch", { id: o.id });
            if (mine === request) confirm(up);
          } catch (err) { fail(err); }
        }));
      }
      $("plugin-picks").replaceChildren(...picks);
    } catch (err) { fail(err); }
  }

  $("add-plugin").onclick = openAdd;
  $("plugin-upload").onclick = () => $("plugin-file").click();
  $("plugin-file").onchange = async () => {
    const file = $("plugin-file").files[0];
    if (!file) return;
    const mine = request;
    $("plugin-picks").replaceChildren(el("li", { className: "none", textContent: "Uploading…" }));
    dialog.querySelector(".error").hidden = true;
    try {
      // Not through api(), which would send the file as JSON.
      const res = await fetch("/api/plugins/upload", { method: "POST", body: file });
      const data = await res.json().catch(() => ({ error: `Upload failed (${res.status})` }));
      if (!res.ok) throw new Error(data.error);
      if (mine === request) confirm(data);
    } catch (err) {
      $("plugin-picks").replaceChildren();
      fail(err);
    }
    $("plugin-file").value = "";
  };

  dialog.querySelector("form").onsubmit = async (e) => {
    e.preventDefault();
    if (!chosen) return;
    const add = $("plugin-add-button"), plugin = chosen, server = adding;
    add.disabled = true;
    dialog.querySelector(".error").hidden = true;
    try {
      if (plugin.uploadId) {
        await api("POST", "/plugins", { uploadId: plugin.uploadId });
        plugin.uploadId = ""; // stored now, if adding it fails
      }
      await api("POST", base(server), { plugin: plugin.id, permissions: plugin.permissions });
      dialog.close();
      if (server === serverID) location.hash = address(plugin.id);
      loadOfficial(); // it is stored now
    } catch (err) { fail(err); }
    add.disabled = false;
  };

  // review asks again, after an update that wants more.
  function review(server, p) {
    adding = server;
    request++;
    dialog.showModal();
    confirm({ id: p.plugin, name: p.name, version: p.version, permissions: p.permissions });
    $("plugin-title").textContent = `Let ${p.name} do more?`;
    $("plugin-add-button").textContent = "Agree";
  }

  return {
    // reset forgets the last server's plugins until the next event.
    reset(server) {
      serverID = server;
      list = [];
      listed = false;
    },
    // set takes what the server's event stream says.
    set(server, plugins) {
      serverID = server;
      list = plugins;
      listed = true;
    },
    // select takes the plugin the address names, if any.
    select(id) { wanted = id; },
    tab: {
      id: "extensions",
      // Others than admins are told only of those with a page they may open.
      allowed: () => can("manage") || list.length > 0,
      open(s) {
        shown = s;
        opened = "";
        drawn = "";
        render();
        loadOfficial();
      },
      update(s) {
        shown = s;
        render();
      },
    },
  };
}
