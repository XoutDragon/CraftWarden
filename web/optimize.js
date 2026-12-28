// The Optimize button: what suits a server, checked when it is pressed. Nothing
// changes until a suggestion is applied, through the same requests as Settings.

export function optimizer({ $, el, api, can, toast, current }) {
  const dialog = $("optimize-dialog"), list = $("optimize-list"), players = $("optimize-players");
  let id = ""; // the server being looked at
  let request = 0; // so that a slow answer can't replace a newer one

  async function check(asked) {
    const mine = ++request;
    $("optimize-status").textContent = "Checking…";
    $("optimize-error").hidden = true;
    try {
      const found = await api("GET", `/servers/${id}/optimize${asked ? `?players=${asked}` : ""}`);
      if (mine === request) show(found);
    } catch (err) {
      if (mine !== request) return;
      $("optimize-status").textContent = "";
      list.replaceChildren();
      $("optimize-found").hidden = true;
      $("optimize-error").textContent = err.message;
      $("optimize-error").hidden = false;
    }
  }

  function show(found) {
    if (!players.value || document.activeElement !== players) players.value = found.players;
    const n = found.suggestions.length;
    $("optimize-status").textContent = !n ? "No suggestions right now." : n === 1 ? "1 suggestion" : `${n} suggestions`;
    $("optimize-memory").textContent = found.memory;
    $("optimize-speed").textContent = found.speed;
    $("optimize-found").hidden = false;
    list.replaceChildren(...found.suggestions.map((s) => {
      const what = el("div", { className: "what" }, el("strong", { textContent: s.title }), el("small", { textContent: s.why }));
      const row = el("li", {}, what);
      if (s.open) {
        row.append(el("a", { className: "btn small", href: `#/${id}/${s.open}`, textContent: "Open mods", onclick: () => dialog.close() }));
      } else if (s.memoryMB || s.setting) {
        const button = el("button", { type: "button", className: "btn small", textContent: "Apply", onclick: () => apply(s, button) });
        button.setAttribute("aria-label", `Apply: ${s.title}`);
        row.append(button);
      }
      return row;
    }));
  }

  async function apply(s, button) {
    const server = id;
    button.disabled = true;
    let restart;
    try {
      if (s.memoryMB) {
        const now = (await api("GET", "/servers")).find((x) => x.id === server);
        await api("PATCH", `/servers/${server}`, { name: now.name, memoryMB: s.memoryMB });
        restart = !!now.startedAt;
      } else {
        const saved = await api("PATCH", `/servers/${server}/properties`, [s.setting]);
        restart = !!saved?.restart.length;
      }
    } catch (err) {
      button.disabled = false;
      if (server !== id || !dialog.open) return toast(err.message);
      $("optimize-error").textContent = err.message;
      $("optimize-error").hidden = false;
      return;
    }
    if (server !== id || !dialog.open) return;
    // The others stay, to be applied before one restart does for all of them.
    $("optimize-error").hidden = true;
    $("optimize-status").textContent = restart ? "Saved. Restart the server to apply it." : "Saved.";
    $("optimize-status").focus(); // the button that had it goes
    button.replaceWith(el("span", { className: "hint", textContent: "Saved" }));
  }

  $("optimize").onclick = () => {
    const s = current();
    id = s.id;
    $("optimize-title").textContent = `Optimize ${s.name}`;
    players.value = "";
    list.replaceChildren();
    $("optimize-found").hidden = true;
    dialog.showModal();
    $("optimize-status").focus(); // not the number, which opens a phone's keyboard
    check();
  };
  players.onchange = () => { if (players.value && players.reportValidity()) check(players.value); };
  dialog.querySelector("form").onsubmit = (e) => { e.preventDefault(); players.blur(); };
  dialog.addEventListener("close", () => { request++; });

  return {
    // A Bedrock server has no memory limit and doesn't say how fast it runs.
    render(s) { $("optimize").hidden = !can("manage") || s.kind === "bedrock" || ["installing", "failed"].includes(s.state); },
  };
}
