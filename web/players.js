// A server's Players page: who plays here, and who may. It reads the
// server's lists, and the panel makes changes with console commands. Like
// app.js it uses only the API.

// The outline from art/icons.svg that the tab has too.
function person() {
  const svg = (name) => document.createElementNS("http://www.w3.org/2000/svg", name);
  const icon = svg("svg"), use = svg("use");
  icon.setAttribute("class", "icon");
  icon.setAttribute("aria-hidden", "true");
  use.setAttribute("href", "art/icons.svg#player");
  icon.append(use);
  return icon;
}

export function playersTab({ $, el, api, can, toast, confirmAction }) {
  let server = null, serverID = "";
  let list = null; // null until loaded
  let failure = "";
  let request = 0;
  let seen = ""; // what of the server the list was loaded for
  let timers = [];

  const live = () => server?.state === "running";
  const bedrock = () => server?.kind === "bedrock";
  // Java names, Floodgate's with a dot in front, and Bedrock's with spaces.
  // Anything else could mean more to Minecraft than a name.
  const plain = (name) => /^[.*]?\w[\w ]{0,30}$/.test(name);
  // Making someone an operator hands them the commands.
  const questions = {
    op: ["Make NAME an operator?", "Make operator", "Operators can use every command, including stopping the server."],
    kick: ["Kick NAME?", "Kick", "They can rejoin straight away."],
    ban: ["Ban NAME?", "Ban", "They are kicked and can't join again until you unban them."],
  };

  async function load() {
    const id = serverID, mine = ++request;
    try {
      const next = await api("GET", `/servers/${id}/players`);
      if (mine !== request) return;
      [list, failure] = [next, ""];
    } catch (err) {
      if (mine !== request) return;
      failure = err.message;
    }
    draw();
  }

  // To the server it was asked for: the page may show another by the time a
  // question is answered.
  async function send(id, action, name) {
    await api("POST", `/servers/${id}/players`, { action, name });
    if (id === serverID) follow();
  }

  // Minecraft writes its lists a moment later: it looks new names up first.
  function follow() {
    const id = serverID, before = JSON.stringify(list);
    timers.forEach(clearTimeout);
    timers = [500, 2000, 5000].map((ms, i) => setTimeout(async () => {
      if (id !== serverID) return;
      await load();
      if (JSON.stringify(list) !== before) timers.forEach(clearTimeout);
      else if (i === 2 && id === serverID) toast("Nothing changed. Minecraft's answer is in the console.");
    }, ms));
  }

  function change(what, name) {
    if (!plain(name)) return toast("That is not a player's name.");
    const id = serverID, question = questions[what];
    if (!question) return send(id, what, name).catch((err) => toast(err.message));
    const [title, button, body] = question;
    confirmAction({ title: title.replace("NAME", () => name), body, button, run: () => send(id, what, name) });
  }

  const ago = (at) => {
    const min = Math.max(0, (Date.now() - new Date(at)) / 60000);
    if (min < 60) return "Here within the last hour";
    if (min < 48 * 60) return `Last here ${Math.round(min / 60) === 1 ? "an hour" : `${Math.round(min / 60)} hours`} ago`;
    if (min < 60 * 24 * 60) return `Last here ${Math.round(min / 1440)} days ago`;
    return `Last here ${new Date(at).toLocaleDateString()}`;
  };

  function row(p) {
    const badges = el("small", { className: "badges" }, [p.operator && "Operator", p.allowed && "Allowed"].filter(Boolean).join(", "));
    if (p.banned) badges.append(badges.textContent ? ", " : "", el("span", { className: "bad", textContent: p.reason ? `Banned: ${p.reason}` : "Banned" }));
    const what = el("div", { className: "what" }, el("strong", { textContent: p.name }),
      el("small", { textContent: p.online ? "Online now" : p.lastSeen ? ago(p.lastSeen) : "Not seen yet" }));
    if (p.former) what.append(el("small", { textContent: "An older account. Someone else has this name now." }));
    if (badges.textContent) what.append(badges);
    const b = (text, act, kind = "") => el("button", { type: "button", className: `btn small ${kind}`, textContent: text, onclick: () => change(act, p.name) });
    const buttons = !live() || p.former || !plain(p.name) ? [] : [
      p.online && b("Kick", "kick"),
      p.allowed ? b("Take off the list", "disallow") : b("Allow", "allow"),
      can("command") && (p.operator ? b("Remove operator", "deop") : b("Make operator", "op")),
      list.bans && (p.banned ? b("Unban", "unban") : b("Ban", "ban", "danger")),
    ].filter(Boolean);
    return el("li", {}, el("span", { className: "picture" }, person()), what,
      el("div", { className: "buttons" }, ...buttons));
  }

  let drawn = "";
  function draw() {
    if (!server) return;
    $("players-off").hidden = live();
    $("player-add").hidden = !live();
    $("player-add").querySelector("[value=ban]").hidden = !list?.bans;
    for (const b of $("player-add").querySelectorAll("[value=op]")) b.hidden = !can("command");
    $("players-unread").hidden = !list?.unread.length;
    $("players-unread").textContent = `CraftWarden couldn't read all of ${list?.unread.join(" and ")}, so some of what is shown here may be wrong. An admin can look at it on the Files page.`;
    const only = $("player-only");
    $("player-access").textContent = !list ? "" : list.onlyAllowed ? "Only allowed players and operators can join." : "Anyone with the address can join.";
    only.hidden = !list || !can("config");
    only.textContent = list?.onlyAllowed ? "Let anyone join" : "Let in only allowed players";
    const filter = $("player-filter").value;
    // Only on a change, so that buttons keep the focus.
    const key = JSON.stringify([serverID, list, failure, live(), filter]);
    if (key === drawn) return;
    drawn = key;
    const note = (textContent) => [el("li", { className: "none", textContent })];
    const shown = list?.players.filter((p) => !filter || p[filter]) ?? [];
    $("player-list").replaceChildren(...(failure ? note(failure) : !list ? note("Loading…")
      : shown.length ? shown.map(row) : note(filter ? "Nobody." : "Nobody has played here yet.")),
    ...(list?.more ? note("Only the latest 1,000 others are listed.") : []));
  }

  $("player-filter").onchange = draw;
  $("player-add").onsubmit = (e) => {
    e.preventDefault();
    const name = e.target.elements.name.value.trim();
    if (!plain(name)) return toast("That is not a player's name.");
    change(e.submitter?.value ?? "allow", name);
    e.target.reset();
  };
  $("player-only").onclick = async () => {
    const id = serverID;
    try {
      await api("PATCH", `/servers/${id}/properties`,
        [{ key: bedrock() ? "allow-list" : "white-list", value: String(!list.onlyAllowed) }]);
      if (id === serverID) follow();
    } catch (err) { toast(err.message); }
  };

  const update = (s) => {
    server = s;
    // Loaded again when someone comes or goes.
    const now = JSON.stringify([s.id, s.state, s.players]);
    if (now !== seen) { seen = now; load(); }
    draw();
  };
  return {
    id: "players", allowed: () => can("players"), update,
    open(s) {
      if (s.id !== serverID) { serverID = s.id; list = null; failure = ""; timers.forEach(clearTimeout); $("player-filter").value = ""; }
      seen = "";
      update(s);
    },
  };
}
