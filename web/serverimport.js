// Bringing servers from another panel, or from plain folders, in the Create a
// server panel: one, or a whole folder of them. Everything read from them is
// written with textContent.

import { worldUpload } from "./worldupload.js";

const numbers = (v) => v.split(".").map(Number);
function older(a, b) {
  const x = numbers(a), y = numbers(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    if ((x[i] ?? 0) !== (y[i] ?? 0)) return (x[i] ?? 0) < (y[i] ?? 0);
  }
  return false;
}

const size = (n) => (n < 1 << 30 ? `${Math.round(n / (1 << 20))} MB` : `${(n / (1 << 30)).toFixed(1)} GB`);
const count = (n, what) => `${n} ${what}${n === 1 ? "" : "s"}`;

// pace guesses how long the rest takes from how fast it went so far.
function pace() {
  let what = null, began = 0, from = 0;
  return (key, done, total) => {
    if (key !== what || done < from) [what, began, from] = [key, Date.now(), done];
    const took = Date.now() - began;
    const text = `${size(done)} of ${size(total)}`;
    if (took < 4000 || done <= from) return text;
    const left = ((total - done) * took) / (done - from) / 60000;
    return `${text}, ${left < 1 ? "less than a minute" : `about ${count(Math.round(left), "minute")}`} left`;
  };
}

// What each state of a server that is being copied is called.
const states = {
  waiting: "Waiting", looking: "Looking at its files…", copying: "Copying…", unpacking: "Unpacking…",
  checking: "Checking the copy…", creating: "Creating the server…", stopped: "Stopped before it was created",
};

export function serverImport({ $, el, api, kindName, kinds }) {
  let form, found = null, changed = () => {}, choose = () => {};
  let filled = ""; // the name we put in, which the next one may replace
  let asked = 0; // a slow list of versions must not replace a newer one
  let rows = []; // the servers of a folder, to choose from
  let job = null; // several that are being created, or were
  let copying = false;
  let following = 0; // so that only the latest look at a job goes on
  let left = pace();

  function fail(message) {
    const error = form.querySelector(".error");
    error.textContent = message;
    error.hidden = !message;
  }

  // --- What is shown ---

  function layout() {
    $("import-from").hidden = copying || !!job;
    $("import-progress").hidden = !copying;
    $("import-many").hidden = !rows.length || !!job;
    $("import-job").hidden = !job;
    $("import-found").hidden = !found;
    changed();
  }

  function bar(box, done, total) {
    if (total) box.value = done / total;
    else box.removeAttribute("value"); // moves without saying how far it is
  }

  function progress(text, done, total) {
    const box = $("import-progress"), was = copying;
    copying = !!text;
    // Read out when it changes, so the numbers are kept out of it.
    const steady = text.replace(/file \d+ of (\d+)/, "$1 files");
    if (box.querySelector("p").textContent !== steady) box.querySelector("p").textContent = steady;
    bar(box.querySelector("progress"), done, total);
    box.querySelector("small").textContent = total ? left(steady, done, total) : "";
    if (was !== copying) layout();
  }

  function show(view) {
    found = view;
    $("import-version").replaceChildren();
    layout();
  }

  // --- Versions ---

  let lists = {};
  async function versionsOf(kind) {
    lists[kind] ??= api("GET", `/versions?kind=${encodeURIComponent(kind)}`);
    try { return await lists[kind]; } catch (err) { lists = {}; throw err; }
  }

  // fitting is which versions a world of version had can go to. pick is the one
  // to begin with, and exact says whether it is the same.
  async function fitting(kind, had) {
    let list = await versionsOf(kind);
    const known = kind !== "bedrock" && /^\d+(\.\d+)+$/.test(had);
    if (known) list = list.filter((v) => !older(v, had));
    if (!list.length) return { list, pick: "", exact: false, about: `Its world was saved by Minecraft ${had}, which CraftWarden can't set up for ${kindName(kind)} yet.` };
    if (known && list.includes(had)) return { list, pick: had, exact: true, about: "" };
    if (known) return { list, pick: list.at(-1), exact: false, about: `CraftWarden can't set up ${kindName(kind)} for Minecraft ${had}. In a newer version its world is converted, and its mods or plugins may need updating.` };
    if (kind === "bedrock") return { list, pick: list[0], exact: true, about: "" };
    return { list, pick: list[0], exact: false, about: "CraftWarden couldn't tell which version it ran. Choose the same one: a newer version converts the world for good." };
  }

  const option = (v) => el("option", { value: v, textContent: v });
  const kindOptions = () => kinds().filter((k) => !k.unavailable && k.id !== "bedrock")
    .map((k) => el("option", { value: k.id, textContent: k.name }));

  // --- One server ---

  const kind = () => found.kind || $("import-kind").value;

  async function versions() {
    const mine = ++asked;
    const select = $("import-version");
    select.replaceChildren(el("option", { value: "", textContent: "Loading versions…" }));
    changed();
    try {
      const fit = await fitting(kind(), found.version);
      if (mine !== asked) return;
      select.replaceChildren(...fit.list.map(option));
      if (fit.pick) select.value = fit.pick;
      $("import-version-about").textContent = fit.about;
    } catch (err) {
      if (mine !== asked) return;
      select.replaceChildren();
      fail(err.message);
    }
    changed();
  }
  $("import-kind").onchange = versions;

  function showFound(view) {
    show(view);
    const type = view.kind ? `${kindName(view.kind)} server` : "server";
    $("import-about").textContent = view.whole
      ? `Found a ${type}${view.version ? ` with a world from Minecraft ${view.version}` : ""}.${view.kind === "vanilla" ? " Data packs can run commands on it" : view.kind === "bedrock" ? " Behavior packs can run scripts on it" : " Mods and plugins are programs that run on this computer"}, so import only servers you trust.`
      : `Found a world${view.version ? ` from Minecraft ${view.version}` : ""}, without a server's files. A new server is made for it.`;
    $("import-notes").replaceChildren(...view.notes.map((textContent) => el("li", { textContent })));
    $("import-kind-field").hidden = !!view.kind;
    $("import-kind-field").querySelector("span").textContent = view.whole ? "Type it was" : "Type";
    $("import-kind").replaceChildren(...kindOptions());
    const name = form.elements.name;
    if (!name.value || name.value === filled) name.value = filled = view.name;
    versions();
  }

  function begin() {
    asked++;
    following++;
    rows = [];
    fail("");
    show(null);
  }

  const uploads = worldUpload({
    drop: $("import-drop"), pickZip: $("import-pick-zip"), pickFolder: $("import-pick-folder"),
    zip: $("import-zip"), folder: $("import-folder"),
    to: "/server-imports", types: [".zip", ".tar.gz", ".tgz", ".tar"], otherwise: "Drop a server's folder, or a .zip or .tar.gz of it.",
    started() {
      begin();
      $("import-stop").hidden = true;
    },
    progress, failed: fail, found: showFound,
  });

  // --- From this computer ---

  // follow asks how far a job is until it is done. It goes on without this page,
  // so nothing is asked while the page is not looked at.
  async function follow(view) {
    const mine = ++following;
    for (;;) {
      if (view?.create) {
        job = view;
        showJob();
      } else if (view?.running) {
        const [one] = view.servers;
        $("import-stop").hidden = false;
        progress(states[one.state] ?? "Copying…", one.done, one.total);
      } else {
        progress("");
        const one = view?.servers[0];
        if (one?.found) showFound(one.found);
        else if (one?.error) fail(one.error.charAt(0).toUpperCase() + one.error.slice(1));
        return;
      }
      if (!view.running) return;
      await new Promise((yes) => { setTimeout(yes, 700); });
      if (mine !== following || $("create-server").hidden) return;
      try {
        view = await api("GET", "/server-imports");
        fail("");
      } catch (err) { fail(err.message); }
      if (mine !== following) return;
      if (!view) {
        job = null;
        layout();
      }
    }
  }

  async function look() {
    const path = $("import-path").value.trim();
    if (!path) return fail("Enter the folder first.");
    uploads.forget();
    begin();
    const mine = following;
    $("import-stop").hidden = true;
    progress("Looking for servers…");
    try {
      const list = await api("POST", "/server-imports/look", { path });
      if (mine !== following) return;
      if (list.length < 2) {
        const view = await api("POST", "/server-imports/copy", { path });
        if (mine === following) await follow(view);
        return;
      }
      progress("");
      showList(list);
    } catch (err) {
      if (mine !== following) return;
      progress("");
      fail(err.message);
    }
  }
  $("import-look").onclick = look;
  // Enter looks, rather than creating the server.
  $("import-path").onkeydown = (e) => {
    if (e.key !== "Enter") return;
    e.preventDefault();
    look();
  };

  async function stop() {
    try {
      await api("DELETE", "/server-imports");
      if (!job?.running) {
        job = null;
        layout();
      }
    } catch (err) { fail(err.message); }
  }
  $("import-stop").onclick = $("import-job-end").onclick = stop;

  // --- Several, to choose from ---

  const chosen = () => rows.filter((r) => r.pick.checked);

  function showList(list) {
    rows = list.map((s) => {
      const r = {
        s,
        pick: el("input", { type: "checkbox", checked: !s.problem && !s.running, disabled: !!s.problem }),
        name: el("input", { value: s.name, maxLength: 40, disabled: !!s.problem }),
        kind: el("select", {}, ...kindOptions()),
        version: el("select", {}),
        about: el("small", {}),
      };
      r.pick.setAttribute("aria-label", `Import ${s.name}, ${s.path}`);
      r.name.setAttribute("aria-label", `Name of ${s.path}`);
      r.kind.setAttribute("aria-label", `Type of ${s.name}`);
      r.version.setAttribute("aria-label", `Minecraft version of ${s.name}`);
      r.kindNow = () => s.kind || r.kind.value;
      r.pick.onchange = r.version.onchange = r.name.oninput = counted;
      r.kind.onchange = () => fill(r);
      r.kind.hidden = !!s.kind;
      const type = s.problem ? "" : [s.kind ? kindName(s.kind) : "Its files don't say what type it was", s.version].filter(Boolean).join(" ");
      const trouble = s.problem ? s.problem.charAt(0).toUpperCase() + s.problem.slice(1) : s.running ? "Running now. Stop it in its own panel before you import it." : "";
      r.row = el("li", {}, r.pick, el("div", {}, r.name, el("small", { textContent: s.path }), ...(type ? [el("small", { textContent: type })] : []),
        ...(trouble ? [el("small", { className: "problem", textContent: trouble })] : []),
        el("div", { className: "choose" }, r.kind, r.version), r.about));
      if (!s.problem) fill(r);
      return r;
    });
    $("import-list").replaceChildren(...rows.map((r) => r.row));
    layout();
    counted();
  }

  async function fill(r) {
    const mine = r.asked = (r.asked ?? 0) + 1;
    r.version.replaceChildren(el("option", { value: "", textContent: "Loading versions…" }));
    try {
      const fit = await fitting(r.kindNow(), r.s.version);
      if (mine !== r.asked) return;
      // Nobody reads every line of a long list, so a world is only converted
      // where that was chosen.
      const first = fit.exact ? [] : [el("option", { value: "", textContent: fit.list.length ? "Choose a version" : "None fits" })];
      r.version.replaceChildren(...first, ...fit.list.map(option));
      r.version.value = fit.exact ? fit.pick : "";
      r.about.textContent = fit.about;
    } catch (err) {
      if (mine !== r.asked) return;
      r.version.replaceChildren(el("option", { value: "", textContent: "Unknown" }));
      r.about.textContent = err.message;
    }
    counted();
  }

  function counted() {
    const able = rows.filter((r) => !r.pick.disabled), some = chosen();
    const unsure = some.filter((r) => !r.version.value).length, unnamed = some.filter((r) => !r.name.value.trim()).length;
    const all = $("import-all");
    all.checked = able.length > 0 && some.length === able.length;
    all.indeterminate = some.length > 0 && !all.checked;
    const parts = [`Found ${count(rows.length, "server")}, ${some.length} chosen.`];
    if (unsure) parts.push(`${count(unsure, "server")} still ${unsure === 1 ? "needs" : "need"} a version.`);
    if (unnamed) parts.push(`${count(unnamed, "server")} still ${unnamed === 1 ? "needs" : "need"} a name.`);
    parts.push("Mods, plugins and packs are programs, so import only servers you trust.");
    const text = parts.join(" ");
    if ($("import-many-about").textContent !== text) $("import-many-about").textContent = text;
    changed();
  }
  $("import-all").onchange = (e) => {
    for (const r of rows) if (!r.pick.disabled) r.pick.checked = e.target.checked;
    counted();
  };

  // --- Several, being created ---

  function showJob() {
    const { servers, running } = job;
    const done = servers.filter((s) => s.state === "done").length;
    const missed = servers.filter((s) => s.state === "failed" || s.state === "stopped").length;
    const about = running
      ? `Importing ${count(servers.length, "server")}: ${done} done. You can leave this page, and it goes on by itself.`
      : `${done} of ${count(servers.length, "server")} imported.${missed ? ` ${missed} ${missed === 1 ? "was" : "were"} not.` : ""}`;
    if ($("import-job-about").textContent !== about) $("import-job-about").textContent = about;
    const list = $("import-job-list");
    if (list.dataset.job !== job.id) {
      list.dataset.job = job.id;
      list.replaceChildren(...servers.map(() => el("li", {})));
    }
    servers.forEach((s, i) => {
      const row = list.children[i];
      const under = s.total && states[s.state] ? left(`${job.id} ${i} ${s.state}`, s.done, s.total) : "";
      // Only what changed is drawn again, so that an opened note stays open.
      if (row.dataset.state !== s.state) {
        row.dataset.state = s.state;
        const said = s.state === "failed" ? el("small", { className: "problem", textContent: s.error.charAt(0).toUpperCase() + s.error.slice(1) })
          : el("small", { textContent: s.state === "done" ? "Imported. Start it from its page." : states[s.state] ?? s.state });
        row.replaceChildren(s.server ? el("a", { href: `#/${s.server}/console`, textContent: s.name }) : el("strong", { textContent: s.name }), said);
        if (["looking", "copying", "unpacking", "checking", "creating"].includes(s.state)) row.append(el("progress", { max: 1 }), el("small", { className: "far" }));
        if (s.found?.notes.length) {
          row.append(el("details", {}, el("summary", { textContent: `Read before you start it (${s.found.notes.length})` }),
            el("ul", { className: "warnings" }, ...s.found.notes.map((textContent) => el("li", { textContent })))));
        }
      }
      const moving = row.querySelector("progress");
      if (moving) {
        bar(moving, s.done, s.total);
        row.querySelector(".far").textContent = under;
      }
    });
    $("import-job-end").textContent = running ? "Stop" : "Import more";
    layout();
  }

  return {
    ready: () => !copying && !job && (rows.length ? chosen().length > 0 && chosen().every((r) => r.version.value && r.name.value.trim())
      : !!found && !!$("import-version").value),
    several: () => rows.length > 0 || !!job,
    busy: () => !!job,
    action: () => `Import ${count(chosen().length, "server")}`,
    takesMemory: () => (rows.length ? chosen().some((r) => r.kindNow() !== "bedrock") : found?.kind !== "bedrock"),
    choice: () => ({ kind: kind(), version: $("import-version").value, import: { uploadId: found.uploadId } }),
    // start brings the ones that were chosen.
    async start(memoryMB) {
      const servers = chosen().map((r) => ({ path: r.s.path, name: r.name.value, kind: r.kindNow(), version: r.version.value }));
      const view = await api("POST", "/server-imports/all", { servers, memoryMB });
      rows = [];
      follow(view);
    },
    // reset empties the form. choose is called if something is still on its way
    // from before, which is then shown.
    async reset(dialogForm, onChange, onRunning) {
      form = dialogForm;
      changed = onChange;
      choose = onRunning;
      uploads.forget();
      asked++;
      filled = "";
      rows = [];
      job = null;
      copying = false;
      left = pace();
      lists = {};
      const mine = ++following;
      show(null);
      let view;
      try { view = await api("GET", "/server-imports"); } catch { return; }
      if (mine !== following || !view || !(view.running || view.create || view.servers[0].found)) return;
      if (view.running) choose();
      follow(view);
    },
  };
}
