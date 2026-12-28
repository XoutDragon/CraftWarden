// The Port forwarding page: what others need to reach, whether the router lets
// them, and a button that asks it to. Like app.js it uses only the API.

const kinds = { java: "Java players", bedrock: "Bedrock players", network: "Java players, for the whole network",
  voice: "voice chat", map: "online map", votes: "votes from server lists", panel: "The panel and its invite pages" };

// What the way to the internet means: a headline and what to do about it.
const ways = {
  good: ["Your router has a public address", "Opening ports on it should work."],
  direct: ["This computer has a public address of its own", "There is no router to open. If friends can't join, allow the port in this computer's firewall, or your hosting company's."],
  cgnat: ["This is CGNAT: your provider shares one internet address among several customers", "Opening ports on your router can't work here. Use one of the other ways below."],
  double: ["Your router is behind another one", "Its internet address is a private one. If the other router is yours, such as a modem from your provider, set it to bridge mode, or forward the ports there too. If it isn't, this is CGNAT: use one of the other ways below."],
  differs: ["Your router's address isn't the one the internet sees", "Your provider, or a VPN on this computer, stands in between. Without a VPN this is most likely CGNAT, and opening ports won't help: use one of the other ways below."],
  hidden: ["Your router has no public address", "It is online, but says it has no address of its own. That means CGNAT, or a second router between it and the internet. If there is no second router of yours, use one of the other ways below."],
};

// Ways that opening ports won't help with, or not alone.
const obstructed = ["cgnat", "double", "differs", "hidden"];

export function portsPage({ $, el, api, toast, confirmAction }) {
  let request = 0; // so a slow answer can't replace a newer one
  let busy = false;

  const portText = (ports) => {
    // Ports in a row are shown as a range.
    const runs = [];
    for (const { port, protocol } of ports) {
      const last = runs.at(-1);
      if (last?.protocol === protocol && last.to === port - 1) last.to = port;
      else runs.push({ protocol, from: port, to: port });
    }
    if (runs.length === 2 && runs[0].from === runs[1].from && runs[0].to === runs[1].to) return `TCP and UDP ${range(runs[0])}`;
    return runs.map((r) => `${r.protocol.toUpperCase()} ${range(r)}`).join(", ");
  };
  const range = ({ from, to }) => (from === to ? `${from}` : `${from}–${to}`);
  const what = (item) => (item.about ? `${item.about}, ${kinds[item.kind]}` : kinds[item.kind]);

  async function run(work) {
    const mine = ++request;
    busy = true;
    $("ports-look").disabled = $("ports-outside").disabled = true;
    for (const b of $("ports-list").querySelectorAll("button")) b.disabled = true;
    let failure = "";
    try {
      const now = await work();
      if (mine === request) show(now);
      if (now.notice) toast(now.notice);
    } catch (err) { failure = err.message; }
    if (mine !== request) return;
    busy = false;
    $("ports-look").disabled = $("ports-outside").disabled = false;
    for (const b of $("ports-list").querySelectorAll("button")) b.disabled = false;
    if (failure) {
      if (!$("ports-list").children.length) $("ports-title").textContent = "";
      toast(failure);
    }
  }

  const post = (path, body) => () => api("POST", `/port-forwarding/${path}`, body);

  function open(item) {
    const go = () => run(post("open", { id: item.id, ports: item.ports }));
    if (item.kind !== "panel") return go();
    confirmAction({ title: "Open the panel to the internet?", body: item.warning, button: "Open", run: go });
  }

  // state is what to say about an item, and which dot goes with it.
  function state(item, now) {
    if (item.state === "open") return ["running", item.ours ? "Open" : "Open, set up in the router"];
    if (item.state === "taken") return ["crashed", "The router sends it to another device"];
    if (now.found) return ["", "Closed"];
    return ["", item.ours ? "Opened earlier. The router doesn't answer now." : ""];
  }

  function row(item, now) {
    const [dot, says] = state(item, now);
    const useless = now.way === "cgnat"; // the router would open it, to nobody
    const notes = [];
    if (item.blocked) notes.push(item.blocked);
    else if (item.warning) notes.push(item.warning);
    if (!item.blocked && item.kind !== "panel" && item.running && !item.listening) {
      notes.push("The server runs, but nothing takes connections on this port yet. Its console may say why.");
    } else if (!item.blocked && !item.running) notes.push("Off now. Nobody can connect until it runs.");
    const address = now.external && ["good", "direct"].includes(now.way) ? now.external : "";
    const info = el("div", { className: "what" },
      el("strong", { textContent: item.name }),
      el("small", { textContent: `${what(item)} · ${portText(item.ports)}` }),
      says ? el("small", { className: "state" }, dot ? el("span", { className: `dot ${dot}` }) : "", says) : "",
      ...notes.map((textContent) => el("small", { textContent })));
    if (item.state === "open" && address && ["java", "network", "bedrock", "map"].includes(item.kind)) {
      const { port } = item.ports[0];
      const text = item.kind === "map" ? `http://${address}:${port}` : port === 25565 ? address : `${address}:${port}`;
      info.append(el("small", {}, item.kind === "map" ? "Address: " : "Friends connect to ",
        el("button", { type: "button", className: "link", textContent: text, title: "Copy address", onclick: () => copy(text) })));
    }
    const button = (textContent, onclick, more = "") => {
      const b = el("button", { type: "button", className: `btn small ${more}`, textContent, onclick, disabled: busy });
      b.setAttribute("aria-label", `${textContent}: ${item.name}, ${what(item)}`);
      return b;
    };
    const buttons = el("div", { className: "row-buttons" });
    if (item.ours) buttons.append(button("Close", () => run(post("close", { id: item.id }))));
    if (item.state === "closed" && !item.blocked && now.found && !useless) buttons.append(button("Open", () => open(item), "primary"));
    return el("li", {}, info, buttons);
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast("Address copied.");
    } catch { toast(text); } // without HTTPS a browser may not allow it
  }

  function show(now) {
    const [title, advice] = ways[now.way] ?? (now.found
      ? ["Your router answers", "But it has no internet address to tell. It may be offline, or behind CGNAT. Check below to find out."]
      : ["Your router can't open ports for you", now.problem ||
        "It didn't answer. If its settings have UPnP or NAT-PMP, turn it on and look again. Any program in your home can then open ports, so some people leave it off and forward ports by hand, as below."]);
    $("ports-title").textContent = now.asked ? title : "Asking your router…";
    $("ports-advice").textContent = !now.asked ? "" : now.way === "good" && now.outside ? "The internet sees the same address, so this is not CGNAT." : advice;
    $("ports-advice").hidden = !$("ports-advice").textContent;
    $("ports-router").classList.toggle("notice", obstructed.includes(now.way));
    const facts = [
      now.found && ["Router", [now.router || now.gateway, `answers over ${now.how}`].join(", ")],
      now.external && ["Router's internet address", now.external],
      now.outside && ["Address the internet sees", now.outside],
      now.computer && ["This computer", now.computer],
    ].filter(Boolean);
    $("ports-facts").replaceChildren(...facts.map(([dt, dd]) => el("div", {}, el("dt", { textContent: dt }), el("dd", { textContent: dd }))));
    // Without the router's word on it, a person can still compare the two.
    $("ports-compare").hidden = !now.outside || now.found || now.way === "direct";
    $("ports-check").hidden = !now.asked || ["cgnat", "double", "hidden", "direct"].includes(now.way);
    $("ports-list").replaceChildren(...now.items.map((item) => row(item, now)));
    $("ports-firewall").hidden = !now.items.some((i) => i.state === "open" && i.running);
    $("ports-none").hidden = now.items.some((i) => i.kind !== "panel");

    $("ports-table").replaceChildren(...now.items.filter((i) => !i.blocked).map((item) => el("tr", {},
      el("td", { textContent: item.kind === "panel" ? item.name : `${item.name}, ${item.about || kinds[item.kind].split(",")[0]}` }), el("td", { textContent: portText(item.ports) }))));
    $("ports-to").textContent = now.computer || "this computer's address";
    const at = $("ports-gateway");
    at.hidden = !now.gateway || now.way === "direct";
    if (now.gateway) at.querySelector("a").href = at.querySelector("a").textContent = `http://${now.gateway}`;
    if (now.asked && !now.found && now.way !== "direct") $("ports-hand").open = true;
    if (obstructed.includes(now.way)) $("ports-other").open = true;
  }

  $("ports-look").onclick = () => run(post("look"));
  $("ports-outside").onclick = () => run(post("outside"));

  return {
    async load() {
      await run(() => api("GET", "/port-forwarding"));
      await run(post("look"));
    },
  };
}
