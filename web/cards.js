// The totals and the cards of servers and networks, and the menu of a card.

export function serverCards({ $, el, api, can, gb, release, stateNames, takesMemory, pictures, fill, power }) {
  // --- The disk, asked for only while cards are on the screen ---

  let storage = { servers: {}, freeMB: 0, totalMB: 0 };
  let next = 0; // when to ask again
  let timer = 0;
  let redraw = () => {};

  async function askStorage() {
    if (document.hidden || ![$("home"), $("net-tiles")].some((x) => x.checkVisibility())) return;
    if (Date.now() < next) return;
    next = Infinity;
    let wait = 60000;
    try {
      storage = await api("GET", "/storage");
      if (storage.measuring) wait = 1500;
    } catch { /* shown as unknown, and asked again */ }
    next = Date.now() + wait;
    clearTimeout(timer);
    timer = setTimeout(askStorage, wait);
    redraw();
  }
  document.addEventListener("visibilitychange", askStorage);

  const size = (mb) => (mb === undefined ? "–" : mb < 1024 ? `${mb} MB` : gb(mb));
  const part = (mb, whole) => `${gb(mb).replace(" GB", "")} of ${gb(whole)}`;
  const sizeOf = (servers) => (servers.some((id) => storage.servers[id] === undefined) ? undefined
    : servers.reduce((n, id) => n + storage.servers[id], 0));

  // --- Totals ---

  let computerMB = 0, cores = 0;
  const share = (part, whole) => (whole ? Math.min(100, Math.round((100 * part) / whole)) : 0);

  function totals(all) {
    const up = all.filter((s) => s.startedAt);
    const sum = (of) => up.reduce((n, s) => n + of(s), 0);
    const show = (name, value, note, filled) => {
      const box = $(`total-${name}`);
      box.querySelector("strong").textContent = value;
      box.querySelector("small").textContent = note;
      const bar = box.querySelector(".meter");
      if (bar) {
        bar.hidden = filled === undefined;
        bar.firstElementChild.style.width = `${filled ?? 0}%`;
        bar.classList.toggle("full", filled >= 90);
      }
    };
    const used = sum((s) => s.usedMB), cpu = share(sum((s) => s.cpu), cores * 100);
    show("servers", `${up.length} running`, `${all.length - up.length} stopped`);
    show("players", `${sum((s) => s.players.length)} online`, up.length ? `room for ${sum((s) => Number(s.maxPlayers) || 0)}` : "no server is running");
    show("memory", used ? gb(used) : "0 GB", computerMB ? `of ${gb(computerMB)}` : "used by servers", computerMB ? share(used, computerMB) : undefined);
    show("cpu", `${cpu}%`, "by servers", cpu);
    const { freeMB, totalMB } = storage;
    show("storage", totalMB ? `${gb(freeMB)} free` : size(sizeOf(all.map((s) => s.id))), totalMB ? `of ${gb(totalMB)}` : "used by servers",
      totalMB ? share(totalMB - freeMB, totalMB) : undefined);
  }

  // --- Cards ---

  const fact = (name) => el("div", {}, el("dt", { textContent: name }), el("dd", {}));

  // What stays the same while the numbers change.
  function card({ href, picture, name, menu }) {
    const li = el("li", { className: "card" }, picture,
      el("div", { className: "about" }, el("a", { href, textContent: name, title: name }),
        el("p", {}, el("span", { className: "dot" }), el("span", { className: "state" }), el("span", { className: "kind" })),
        el("small", { className: "problem", hidden: true })),
      el("dl", {}, fact("Players"), fact("Memory"), fact("Storage")));
    // Only with something to offer for this one.
    if (menu().length) {
      const more = el("button", { type: "button", className: "card-more", title: "Actions", textContent: "\u22ee", onclick: () => {
        const at = more.getBoundingClientRect();
        openMenu(name, menu(), at.right, at.bottom + 4, more, true);
      } });
      more.setAttribute("aria-label", `Actions for ${name}`);
      more.setAttribute("aria-haspopup", "menu");
      li.append(more);
      li.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        // From the keyboard it has no place of its own.
        const at = li.getBoundingClientRect(), mouse = e.clientX || e.clientY;
        openMenu(name, menu(), mouse ? e.clientX : at.left + 24, mouse ? e.clientY : at.top + 24, li.querySelector("a"));
      });
    }
    return li;
  }

  function update(li, { dot, state, kind, players, memory, stored, problem }) {
    const text = (box, value) => { if (box.textContent !== value) box.textContent = value; };
    li.querySelector(".dot").className = `dot ${dot}`;
    text(li.querySelector(".state"), state);
    text(li.querySelector(".kind"), kind);
    [players, memory, stored].forEach((value, i) => text(li.querySelectorAll("dd")[i], value));
    const small = li.querySelector(".problem");
    small.hidden = !problem;
    text(small, problem ?? "");
  }

  function servers(box, list) {
    fill(box, list.map((s) => [pictures.serverKey(s.id), s.name]), () => list.map((s) => card({
      href: `#/${s.id}/console`, picture: pictures.server(s.id), name: s.name, menu: () => power.server(s.id) })));
    list.forEach((s, i) => update(box.children[i], {
      dot: s.state, state: stateNames[s.state], kind: release(s),
      players: s.startedAt ? `${s.players.length} of ${s.maxPlayers}` : "–",
      memory: s.startedAt && s.usedMB ? takesMemory(s.kind) ? part(s.usedMB, s.memoryMB) : gb(s.usedMB) : "–",
      stored: size(storage.servers[s.id]), problem: s.backupWarning && "Backups are failing" }));
  }

  function networks(box, list, all) {
    fill(box, list.map(({ n }) => [pictures.networkKey(n), n.name]), () => list.map(({ n }) => card({
      href: `#/net-${n.id}`, picture: pictures.network(n), name: n.name, menu: () => power.network(n.id) })));
    list.forEach(({ n, state }, i) => {
      const used = n.worlds.reduce((sum, w) => sum + (all.find((s) => s.id === w.server)?.usedMB ?? 0), 0);
      const up = !["stopped", "crashed", "failed"].includes(n.state);
      update(box.children[i], { dot: state.dot, state: state.name, kind: n.worlds.length === 1 ? "1 server" : `${n.worlds.length} servers`,
        players: up ? `${n.players.length}` : "–", memory: used ? part(used, n.memoryMB) : "–",
        stored: size(sizeOf(n.worlds.map((w) => w.server))) });
    });
  }

  // --- The menu of a card, opened by a right click or its button ---

  const menu = $("card-menu");
  let back = null; // what had the focus

  function closeMenu(focus) {
    if (menu.hidden) return;
    menu.hidden = true;
    if (focus && back?.isConnected) back.focus();
  }

  // items are { text, run, off, danger }; off says why it can't be used now.
  function openMenu(name, items, x, y, from, right) {
    back = from;
    menu.setAttribute("aria-label", `Actions for ${name}`);
    menu.replaceChildren(...items.map(({ text, run, off, danger }) => {
      const b = el("button", { type: "button", tabIndex: -1, className: danger ? "danger" : "" }, el("span", { textContent: text }),
        ...(off ? [el("small", { textContent: off })] : []));
      b.setAttribute("role", "menuitem");
      if (off) b.setAttribute("aria-disabled", "true");
      b.onclick = () => {
        if (off) return;
        closeMenu(true);
        run();
      };
      return b;
    }));
    menu.hidden = false;
    const { width, height } = menu.getBoundingClientRect();
    menu.style.left = `${Math.max(8, Math.min(right ? x - width : x, innerWidth - width - 8))}px`;
    menu.style.top = `${Math.max(8, Math.min(y, innerHeight - height - 8))}px`;
    (menu.querySelector("button:not([aria-disabled])") ?? menu.firstElementChild)?.focus();
  }

  menu.onkeydown = (e) => {
    const rows = [...menu.children], at = rows.indexOf(document.activeElement);
    const to = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: rows.length - 1 }[e.key];
    if (to !== undefined) rows[(to + rows.length) % rows.length].focus();
    else if (e.key === "Escape" || e.key === "Tab") closeMenu(true);
    else return;
    e.preventDefault();
  };
  menu.oncontextmenu = (e) => e.preventDefault();
  document.addEventListener("pointerdown", (e) => { if (!menu.contains(e.target)) closeMenu(); });
  document.addEventListener("scroll", () => closeMenu(), true);
  window.addEventListener("resize", () => closeMenu());
  window.addEventListener("hashchange", () => closeMenu());

  return {
    servers, networks, totals, askStorage,
    computer(system) { computerMB = system.memoryMB; cores = system.cores; },
    onChange(fn) { redraw = fn; },
  };
}
