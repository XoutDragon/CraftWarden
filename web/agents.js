// The "AI agents" page: tokens that let an agent use this panel over MCP. A new
// token is shown once, with the setup to copy, and can't be read back.

const powers = {
  view: "See servers, consoles and players",
  control: "Start, stop, restart and back up",
  command: "Run console commands",
  content: "Add mods and plugins, and update servers",
  develop: "Develop extensions: run programs it writes on this computer, once turned on below",
};

export function agentsPage({ $, el, api, toast, confirmAction, servers }) {
  const d = $("token-dialog");
  const form = d.querySelector("form");
  const error = d.querySelector(".error");

  const when = (time) => new Date(time).toLocaleDateString(undefined, { dateStyle: "medium" });

  const development = developmentSection({ $, el, api, toast, servers });

  async function load() {
    let tokens;
    try {
      tokens = await api("GET", "/tokens");
    } catch (err) { return toast(err.message); }
    development.watch();
    $("token-list").replaceChildren(...tokens.map(row));
    $("no-tokens").hidden = tokens.length > 0;
  }

  function row(token) {
    const names = (servers() ?? []).filter((s) => token.servers.includes(s.id)).map((s) => s.name);
    const gone = token.servers.length - names.length;
    if (gone > 0) names.push(`${gone} deleted`);
    const expired = token.expires && new Date(token.expires) <= new Date();
    const facts = [
      `Can ${token.permissions.join(", ")}`,
      token.allServers ? "All servers" : names.join(", "),
      expired ? `Expired ${when(token.expires)}` : token.expires ? `Expires ${when(token.expires)}` : "Does not expire",
      token.lastUsed ? `Last used ${new Date(token.lastUsed).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}` : "Never used",
    ];
    return el("li", {},
      el("div", { className: "what" }, el("strong", { textContent: token.name }),
        el("small", { textContent: facts.join(" · ") })),
      el("button", { type: "button", className: "btn small danger", textContent: "Revoke", onclick: () => confirmAction({
        title: `Revoke ${token.name}?`, body: "Whatever uses this token stops working at once.",
        button: "Revoke token", run: async () => { await api("DELETE", `/tokens/${encodeURIComponent(token.id)}`); load(); } }) }));
  }

  function check(name, value, label, note, props = {}) {
    return el("label", { className: "choice" }, el("input", { type: "checkbox", name, value, ...props }),
      el("span", {}, label, ...(note ? [el("small", { textContent: note })] : [])));
  }

  // The token is in the page only while this is open.
  function show(token) {
    const url = `${location.origin}/mcp`;
    // Claude Desktop only takes programs, so one carries the requests. Some
    // systems split arguments at spaces, so the token goes in a variable.
    const args = ["-y", "mcp-remote@0.19.1", url, "--header", "Authorization:${AUTH_HEADER}"];
    if (location.protocol === "http:" && !["localhost", "127.0.0.1"].includes(location.hostname)) args.push("--allow-http");
    const desktop = { command: "npx", args, env: { AUTH_HEADER: `Bearer ${token}` } };
    const texts = {
      "token-value": token,
      "token-url": url,
      "token-claude": `claude mcp add --transport http craftwarden ${url} --header "Authorization: Bearer ${token}"`,
      "token-desktop": JSON.stringify({ mcpServers: { craftwarden: desktop } }, null, 2),
      "token-json": JSON.stringify({ mcpServers: { craftwarden: { type: "http", url, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
    };
    for (const [id, text] of Object.entries(texts)) $(id).textContent = text;
    const done = $("token-shown");
    done.onclose = () => { for (const id of Object.keys(texts)) $(id).textContent = ""; };
    done.showModal();
  }

  for (const button of document.querySelectorAll("[data-copy]")) {
    button.onclick = async () => {
      const node = $(button.dataset.copy);
      // Browsers only offer copying over HTTPS or from this computer.
      if (!navigator.clipboard) {
        getSelection().selectAllChildren(node);
        return toast("Selected. Copy it with Ctrl+C or ⌘C.");
      }
      await navigator.clipboard.writeText(node.textContent);
      toast("Copied.");
    };
  }

  $("new-token").onclick = () => {
    form.reset();
    error.hidden = true;
    $("token-powers").replaceChildren(...Object.entries(powers).map(([value, label]) =>
      check("permission", value, label, "", value === "view" ? { checked: true, disabled: true } : {})));
    $("token-servers").replaceChildren(...(servers() ?? []).map((s) => check("server", s.id, s.name)));
    $("token-servers").disabled = false;
    d.showModal();
  };
  form.elements.allServers.onchange = () => { $("token-servers").disabled = form.elements.allServers.checked; };

  form.onsubmit = async (e) => {
    e.preventDefault();
    const ticked = (name) => [...form.querySelectorAll(`[name=${name}]:checked`)].map((input) => input.value);
    const button = form.querySelector(".buttons .primary");
    button.disabled = true;
    error.hidden = true;
    try {
      const all = form.elements.allServers.checked;
      const made = await api("POST", "/tokens", {
        name: form.elements.name.value, permissions: ticked("permission"),
        allServers: all, servers: all ? [] : ticked("server"),
        expiresDays: Number(form.elements.expiresDays.value),
      });
      d.close();
      show(made.token);
      load();
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    }
    button.disabled = false;
  };

  return { load };
}

// Plugin development: turned on for one agent, one server and one folder. While
// the page is open it is asked for again every few seconds, so that an agent
// waiting for approval is seen.
function developmentSection({ $, el, api, toast, servers }) {
  const form = $("dev-setup");
  const error = form.querySelector(".error");
  let shown = "";
  let timer;

  const fail = (err) => toast(err.message);

  async function refresh() {
    clearTimeout(timer);
    if ($("agents").hidden) return;
    try {
      const [state, tokens] = await Promise.all([api("GET", "/plugins/development"), api("GET", "/tokens")]);
      const able = tokens.filter((t) => t.permissions.includes("develop") && !(t.expires && new Date(t.expires) <= new Date()));
      const list = (servers() ?? []).map((s) => ({ id: s.id, name: s.name }));
      // Only drawn again when something changed, so that typing is not lost.
      const now = JSON.stringify([state, able.map((t) => [t.id, t.name]), list]);
      if (now !== shown) {
        shown = now;
        draw(state, able, list);
      }
    } catch (err) { fail(err); }
    timer = setTimeout(refresh, 2000);
  }

  function options(select, items) {
    const chosen = select.value;
    select.replaceChildren(...items.map((i) => el("option", { value: i.id, textContent: i.name })));
    if (items.some((i) => i.id === chosen)) select.value = chosen;
  }

  function draw(state, tokens, list) {
    form.hidden = state.on;
    $("dev-on").hidden = !state.on;
    options(form.elements.token, tokens);
    options(form.elements.server, list);
    $("dev-no-token").hidden = tokens.length > 0;
    const name = list.find((s) => s.id === state.server)?.name ?? state.server;
    if (state.on) {
      const until = new Date(state.expires).toLocaleTimeString(undefined, { timeStyle: "short" });
      $("dev-status").textContent = `On for ${state.agent}, on ${name}, until ${until}. Folder: ${state.folder}` +
        (state.askEveryTime ? ". Every load asks first." : "");
    }
    const waiting = state.plugins.filter((p) => p.state === "waiting for approval");
    $("dev-pending").replaceChildren(...waiting.map((p) => approval(state, name, p)));
    $("dev-plugins").replaceChildren(...state.plugins.filter((p) => !waiting.includes(p)).map((p) =>
      el("li", {}, el("div", { className: "what" }, el("strong", { textContent: `${p.name || p.plugin} ${p.version}` }),
        el("small", { textContent: [p.state, p.problem, `file ${p.file}`].filter(Boolean).join(" · ") })))));
  }

  function approval(state, server, p) {
    const answer = async (allow, button) => {
      button.disabled = true;
      try {
        await api("POST", `/plugins/development/approvals/${encodeURIComponent(p.plugin)}`, { allow, sha256: p.sha256 });
      } catch (err) { fail(err); }
      shown = "";
      refresh();
    };
    const allow = el("button", { type: "button", className: "btn primary", textContent: "Allow" });
    const refuse = el("button", { type: "button", className: "btn", textContent: "Refuse" });
    allow.onclick = () => answer(true, allow);
    refuse.onclick = () => answer(false, refuse);
    const without = p.permissions.filter((x) => !p.granted.includes(x));
    return el("div", { className: "notice approval" },
      el("p", {}, el("strong", { textContent: `${state.agent} wants to run the extension “${p.name}” (${p.plugin}) on ${server}.` })),
      el("p", { textContent: `It asks for: ${p.permissions.join(", ") || "nothing"}.` +
        (without.length ? ` It won't get ${without.join(", ")}, which the agent's token lacks.` : "") }),
      el("p", { textContent: `From ${p.file} in ${state.folder}` }),
      el("p", { textContent: "This lets the agent run programs it writes on this computer, as the user CraftWarden runs as. They can read and change that user's files." }),
      el("div", { className: "buttons" }, refuse, allow));
  }

  form.onsubmit = async (e) => {
    e.preventDefault();
    error.hidden = true;
    try {
      await api("PUT", "/plugins/development", {
        token: form.elements.token.value, server: form.elements.server.value,
        folder: form.elements.folder.value, askEveryTime: form.elements.askEveryTime.checked,
      });
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    }
    shown = "";
    refresh();
  };

  $("dev-off").onclick = async () => {
    try {
      await api("DELETE", "/plugins/development");
    } catch (err) { fail(err); }
    shown = "";
    refresh();
  };

  return { watch: refresh };
}
