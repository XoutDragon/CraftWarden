// The Servers and networks page, and the pictures of servers and networks.
// Like app.js it uses only the API.

import { serverCards } from "./cards.js";

export function serversPage({ $, el, api, can, toast, onDialogSubmit, stateNames, release, takesMemory, gb, power }) {
  let icons = { servers: {}, networks: {} }; // who has a picture, and when it changed

  // --- Pictures ---

  // Decorative: the name is always next to it.
  function image(src) {
    const img = el("img", { src, alt: "", draggable: false });
    // One that a mod left damaged can't be shown.
    img.onerror = () => { img.onerror = null; img.src = "art/earth.svg"; };
    return img;
  }

  const serverImage = (id) => image(icons.servers[id] ? `api/servers/${id}/icon?v=${icons.servers[id]}` : "art/earth.svg");
  const serverPicture = (id) => el("span", { className: "picture" }, serverImage(id));

  // A network without a picture of its own shows those of its first four
  // servers side by side.
  function networkPicture(n) {
    if (icons.networks[n.id]) {
      return el("span", { className: "picture" }, image(`api/networks/${n.id}/icon?v=${icons.networks[n.id]}`));
    }
    if (n.worlds.length === 1) return serverPicture(n.worlds[0].server);
    return el("span", { className: "picture several" }, ...n.worlds.slice(0, 4).map((w) => serverImage(w.server)));
  }

  // fill replaces what is in a box, only if it changed: pictures would flicker.
  function fill(box, key, make) {
    const text = JSON.stringify(key);
    if (box.dataset.shows === text) return;
    box.dataset.shows = text;
    const at = [...box.querySelectorAll("a")].indexOf(document.activeElement);
    box.replaceChildren(...make());
    if (at >= 0) box.querySelectorAll("a")[at]?.focus();
  }

  const serverKey = (id) => [id, icons.servers[id]];
  const networkKey = (n) => [n.id, icons.networks[n.id], n.worlds.slice(0, 4).map((w) => serverKey(w.server))];

  const cards = serverCards({ $, el, api, can, gb, release, stateNames, takesMemory, fill, power,
    pictures: { server: serverPicture, network: networkPicture, serverKey, networkKey } });

  // --- The list at the side, on every page ---

  // here says which server's or network's page is shown. A network's own servers
  // are listed while it, or one of them, is. Both can have the same id.
  // There is room for a few, so that the other pages stay in view: the one that
  // is shown, then those in trouble, running, and the rest, in their usual order.
  const room = 5;
  const urgency = (dot) => (dot === "crashed" || dot === "failed" ? 1 : dot === "stopped" ? 3 : 2);
  function few(list, most, rank) {
    if (list.length <= most) return list;
    const kept = new Set([...list].sort((a, b) => rank(a) - rank(b)).slice(0, most));
    return list.filter((x) => kept.has(x));
  }

  function side(alone, networks, here) {
    const all = alone.length + networks.length;
    const item = (href, shown, picture, name, state, stateName, players, inside) => {
      const a = el("a", { href, title: `${name}: ${stateName}` }, picture, el("span", { className: "name", textContent: name }),
        players ? el("small", { textContent: players, title: `${players} online` }) : "",
        el("span", { className: `dot ${state}` }), el("span", { className: "unseen", textContent: stateName }));
      if (shown) a.setAttribute("aria-current", "page");
      return el("li", { className: inside ? "inside" : "" }, a);
    };
    const open = ({ n }) => n.id === here.network || n.worlds.some((w) => w.server === here.server);
    const entries = few([...alone.map((s) => ({ s, dot: s.state })), ...networks.map((x) => ({ ...x, dot: x.state.dot }))], room,
      (x) => ((x.s ? x.s.id === here.server : open(x)) ? 0 : urgency(x.dot)));
    alone = entries.filter((x) => x.s).map((x) => x.s);
    networks = entries.filter((x) => x.n);
    const worlds = (n) => few(n.worlds, room, (w) => (w.server === here.server ? 0 : urgency(w.state)));
    $("nav-all").hidden = all <= room;
    $("nav-all").textContent = `Show all ${all}`;
    fill($("side-servers"), [here, alone.map((s) => [serverKey(s.id), s.name, s.state, s.players.length]),
      networks.map((x) => [networkKey(x.n), x.n.name, x.state, x.n.players.length,
        open(x) && worlds(x.n).map((w) => [serverKey(w.server), w.name, w.state, w.players.length])])],
    () => [
      ...alone.map((s) => item(`#/${s.id}/console`, s.id === here.server, serverPicture(s.id), s.name, s.state, stateNames[s.state], s.players.length)),
      ...networks.flatMap((x) => [
        item(`#/net-${x.n.id}`, x.n.id === here.network,
          networkPicture(x.n), x.n.name, x.state.dot, x.state.name, x.n.players.length),
        ...(open(x) ? worlds(x.n).map((w) => item(`#/${w.server}/console`, w.server === here.server,
          serverPicture(w.server), w.name, w.state, stateNames[w.state] ?? w.state, w.players.length, true)) : []),
      ]),
    ]);
  }

  // What someone should look at, the worst first.
  function troubles(all, networks) {
    const down = [], soon = [], small = [];
    for (const { n } of networks) {
      if (n.state === "crashed" || n.state === "failed") down.push([`#/net-${n.id}`, n.name, n.message || "The network stopped by itself."]);
    }
    for (const s of all) {
      if (s.restartAt) small.push([`#/${s.id}/console`, s.name, "It crashed, and starts again in a moment."]);
      else if (s.state === "crashed") down.push([`#/${s.id}/console`, s.name, s.message || "The server crashed."]);
      if (s.state === "failed") down.push([`#/${s.id}/console`, s.name, s.message || "Setting it up failed."]);
      if (s.backupWarning) soon.push([`#/${s.id}/backups`, s.name, s.backupWarning]);
      if (s.needsRestart && s.startedAt) small.push([`#/${s.id}/console`, s.name, "Restart it to apply your changes."]);
    }
    return [...down, ...soon, ...small];
  }

  // --- Choosing a picture ---

  const d = $("picture-dialog"), form = d.querySelector("form"), canvas = d.querySelector("canvas");
  const save = form.querySelector(".btn.primary"), error = form.querySelector(".error");
  let chosen = false;

  // choose opens the dialog for a server or a network.
  function choose({ kind, id, name, side, preview }) {
    const path = `/api/${kind}/${id}/icon`;
    const has = () => !!icons[kind][id];
    chosen = false;
    form.reset();
    canvas.width = canvas.height = side;
    d.querySelector("h2").textContent = `Picture of ${name}`;
    d.querySelector(".hint").textContent = kind === "servers"
      ? "Players see it in Minecraft's server list too, once the server has restarted."
      : "Players see it in Minecraft's server list. Without one, they see the starting world's.";
    d.querySelector(".now").replaceChildren(preview);
    d.querySelector(".now").hidden = false;
    canvas.hidden = true;
    save.disabled = true;
    $("picture-remove").hidden = !has();
    const send = async (method, body) => {
      const res = await fetch(path, { method, body }).catch(() => { throw new Error("CraftWarden isn't responding. Check that it is still running."); });
      if (res.status === 401) location.reload();
      if (!res.ok) {
        const { error: text = `Request failed (${res.status})` } = await res.json().catch(() => ({}));
        throw new Error(text.charAt(0).toUpperCase() + text.slice(1));
      }
    };
    onDialogSubmit(d, async () => {
      if (!chosen) throw new Error("Choose a picture first.");
      await send("PUT", await new Promise((done) => { canvas.toBlob(done, "image/png"); }));
      toast("Picture saved.");
    });
    $("picture-remove").onclick = async () => {
      try {
        await send("DELETE");
        d.close();
        toast("Picture removed.");
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      }
    };
    d.showModal();
  }

  $("picture-pick").onclick = () => $("picture-file").click();
  $("picture-file").onchange = async () => {
    const file = $("picture-file").files[0];
    $("picture-file").value = "";
    if (!file) return;
    error.hidden = true;
    try {
      const picture = await createImageBitmap(file);
      // The middle square of it, at the size that is kept.
      const from = Math.min(picture.width, picture.height), to = canvas.width;
      const g = canvas.getContext("2d");
      g.clearRect(0, 0, to, to);
      g.imageSmoothingQuality = "high";
      g.imageSmoothingEnabled = from > to; // pixel art stays sharp when enlarged
      g.drawImage(picture, (picture.width - from) / 2, (picture.height - from) / 2, from, from, 0, 0, to, to);
      picture.close();
      chosen = true;
      canvas.hidden = false;
      d.querySelector(".now").hidden = true;
      save.disabled = false;
    } catch {
      error.textContent = "That file can't be read as a picture. Try a PNG or JPEG.";
      error.hidden = false;
    }
  };

  return {
    set(next) { icons = next; },
    serverCards(box, list) { cards.servers(box, list); cards.askStorage(); },
    onChange: cards.onChange,
    side,
    computer: cards.computer,
    // render draws the page: totals, servers on their own, then networks.
    render(alone, networks, all) {
      cards.totals(all);
      const bad = troubles(all, networks);
      $("attention").hidden = !bad.length;
      fill($("troubles"), bad, () => bad.map(([href, name, text]) =>
        el("li", {}, el("a", { href, textContent: name }), el("span", { textContent: text }))));
      $("alone").hidden = !alone.length;
      $("networks").hidden = !networks.length;
      cards.servers($("alone-list"), alone);
      cards.networks($("network-list"), networks, all);
      cards.askStorage();
    },
    // The address of the picture players see in Minecraft's list, or "".
    listIcon(id, network) {
      if (network && icons.networks[network]) return `api/networks/${network}/icon?v=${icons.networks[network]}`;
      return icons.servers[id] ? `api/servers/${id}/icon?v=${icons.servers[id]}` : "";
    },
    // The picture beside the name at the top of a page.
    showServer: (box, s) => fill(box, serverKey(s.id), () => [serverPicture(s.id)]),
    showNetwork: (box, n) => fill(box, networkKey(n), () => [networkPicture(n)]),
    chooseForServer: (s) => can("config", s.id) && choose({ kind: "servers", id: s.id, name: s.name, side: 64, preview: serverPicture(s.id) }),
    chooseForNetwork: (n) => can("manage") && choose({ kind: "networks", id: n.id, name: n.name, side: 256, preview: networkPicture(n) }),
  };
}
