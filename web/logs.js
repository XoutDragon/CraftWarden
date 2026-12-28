// A server's Logs page: what it wrote on earlier runs, and its crash reports.
// Like app.js it uses only the API.

const maxLines = 5000; // in the page at once

export function logsTab({ $, el, api, can, problemIn }) {
  let serverID = "";
  let files = null; // null until listed
  let chosen = ""; // the name of the log on the right
  let lines = [];
  let cut = false;
  let request = 0;

  const day = (at) => new Date(at).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  const size = (n) => (n < 1024 ? `${n} B` : n < 1 << 20 ? `${Math.round(n / 1024)} KB` : `${(n / (1 << 20)).toFixed(1)} MB`);
  const title = (f) => (f.name === "logs/latest.log" ? "Latest log" : f.name.split("/").pop());

  function draw(message = "") {
    const items = (files ?? []).map((f) => {
      const b = el("button", { type: "button", onclick: () => open(f.name) }, title(f),
        el("small", { textContent: `${f.crash ? "Crash report, " : ""}${day(f.modified)}, ${size(f.size)}` }));
      b.setAttribute("aria-pressed", f.name === chosen);
      return el("li", {}, b);
    });
    $("log-files").replaceChildren(...(items.length ? items
      : [el("li", { className: "none", textContent: message || (files ? "None yet. Minecraft writes one when the server starts." : "Loading…") })]));
  }

  function show(message = "") {
    const find = $("log-find").value.trim().toLowerCase(), crash = chosen.startsWith("crash-reports/");
    const problems = $("log-problems").checked && !crash;
    $("log-problems").parentNode.hidden = crash;
    // The lines after a problem, such as where in the program it was, go with it.
    let last = "";
    const fits = [];
    for (const text of lines) {
      if (/^\[|^\d{4}-/.test(text)) last = problemIn(text);
      if ((!problems || last) && (!find || text.toLowerCase().includes(find))) fits.push([text, last]);
    }
    const shown = fits.slice(-maxLines);
    $("log-text").replaceChildren(...shown.map(([textContent, className]) => el("div", { className, textContent })));
    $("log-status").textContent = message || (!chosen ? "" : [
      find || problems ? `${fits.length.toLocaleString()} of ${lines.length.toLocaleString()} lines` : "",
      fits.length > maxLines ? `only the last ${maxLines.toLocaleString()} are shown` : cut ? "the start is left out, as the log is long" : "",
    ].filter(Boolean).join(", "));
  }

  async function open(name) {
    const id = serverID, mine = ++request;
    chosen = name;
    lines = [];
    draw();
    $("log-name").textContent = title({ name });
    show("Loading…");
    try {
      const log = await api("GET", `/servers/${id}/logs/text?name=${encodeURIComponent(name)}`);
      if (mine !== request) return;
      lines = log.text.replace(/\r\n/g, "\n").replace(/\n$/, "").split("\n");
      cut = log.cut;
      show();
      // A log ends with the latest, and a crash report begins with what matters.
      $("log-text").scrollTop = name.startsWith("logs/") ? $("log-text").scrollHeight : 0;
    } catch (err) { if (mine === request) show(err.message); }
  }

  $("log-find").oninput = () => show();
  $("log-problems").onchange = () => show();

  return {
    id: "logs", allowed: () => can("logs"),
    async open(s) {
      const id = s.id;
      if (id !== serverID) {
        serverID = id;
        files = null;
        chosen = "";
        lines = [];
        $("log-find").value = "";
        $("log-problems").checked = false;
        $("log-name").textContent = "Choose a log";
        show();
      }
      draw();
      try {
        const next = await api("GET", `/servers/${id}/logs`);
        if (id !== serverID) return;
        files = next;
        draw();
        if (files.length) open(files.some((f) => f.name === chosen) ? chosen : files[0].name);
      } catch (err) { if (id === serverID) draw(err.message); }
    },
  };
}
