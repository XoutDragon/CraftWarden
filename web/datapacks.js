// The Datapacks tab. Like app.js it uses only the API.
import { browser, jobDone, note, row, sides } from "./browse.js";

export function datapacksTab({ $, el, api, can, toast, confirmAction, attempt }) {
  let serverID = "";
  let server = null; // the latest view of it
  let packs = null; // null until listed
  let failure = "";
  let busy = false; // a job was running when we last looked
  let request = 0; // so a slow answer for another server can't win
  let drawn = "";

  const path = (name = "") => `/servers/${serverID}/datapacks${name && `/${encodeURIComponent(name)}`}`;
  const stopped = () => !server?.job && ["stopped", "crashed"].includes(server?.state);
  const worldWarning = "If it adds biomes, dimensions or other world generation, the world may not load without it.";

  async function load() {
    const mine = ++request;
    try {
      const list = await api("GET", path());
      if (mine !== request) return;
      packs = list;
      failure = "";
    } catch (err) {
      if (mine !== request) return;
      packs = null;
      failure = err.message;
    }
    render();
    results.redraw(); // what is added is no longer offered
  }

  function render() {
    const edit = can("content");
    $("datapack-upload").hidden = !can("manage") || !!failure;
    $("panel-datapacks").classList.toggle("alone", !edit);
    $("datapack-hint").hidden = !edit || stopped() || !packs?.length;
    // Rebuild only on change, so buttons keep focus while stats update.
    const key = JSON.stringify([serverID, stopped(), failure, packs]);
    if (key === drawn) return;
    drawn = key;
    const say = (text, className) => $("datapack-list").replaceChildren(note(el, text, className));
    if (failure) return say(failure, "error");
    if (!packs) return say("Loading…");
    if (!packs.length) return say("No datapacks in this world.");
    $("datapack-list").replaceChildren(...packs.map((p) => {
      const about = [p.version, p.folder ? "Folder" : "", p.enabled ? "" : "Disabled"].filter(Boolean).join(" · ");
      const show = (buttons = []) => row(el, { name: p.title || p.name, icon: p.icon, text: p.description,
        details: [about, p.title && p.name], off: !p.enabled, buttons });
      if (!edit) return show();
      const buttons = [
        el("button", { type: "button", className: "btn small", textContent: p.enabled ? "Disable" : "Enable",
          onclick: () => toggle(p) }),
        el("button", { type: "button", className: "btn small danger", textContent: "Remove", onclick: () => remove(p) }),
      ];
      for (const b of buttons) b.disabled = !stopped();
      return show(buttons);
    }));
  }

  function toggle(p) {
    const url = path(p.name);
    const run = async () => {
      await api("PATCH", url, { enabled: !p.enabled });
      await load();
    };
    if (!p.enabled) return attempt(run)();
    confirmAction({ title: `Disable ${p.title || p.name}?`, body: worldWarning, button: "Disable", run });
  }

  function remove(p) {
    const url = `${path(p.name)}?enabled=${p.enabled}`;
    confirmAction({
      title: `Remove ${p.title || p.name}?`, body: `It moves to data/trash in CraftWarden's folder. ${worldWarning}`,
      button: "Remove", run: async () => { await api("DELETE", url); await load(); },
    });
  }

  // review shows what would be added before doing it.
  async function review(projectId, button) {
    const id = serverID;
    button.disabled = true;
    let plan;
    try { plan = await api("POST", `/servers/${id}/datapacks/plan`, { projectId }); } finally { button.disabled = false; }
    if (id !== serverID) return;
    const d = $("content-plan-dialog"), error = d.querySelector(".error");
    d.querySelector("h2").textContent = "Add to this world";
    const kind = plan.versionType === "release" ? "" : ` (${plan.versionType}: no release is available)`;
    $("plan-items").replaceChildren(el("li", { textContent: `${plan.name} ${plan.version}${kind}` }),
      ...(stopped() ? [] : [el("li", { textContent: "The server takes it in at its next start." })]));
    $("plan-trust").textContent = "A datapack can run any command in the game. Add only ones you trust.";
    $("plan-warnings").replaceChildren(...plan.warnings.map((textContent) => el("li", { textContent })));
    $("plan-blocked-note").hidden = error.hidden = true;
    $("plan-blocked").replaceChildren();
    const go = d.querySelector(".buttons button:not([data-close])");
    go.disabled = false;
    go.textContent = "Add";
    d.querySelector("form").onsubmit = async (e) => {
      e.preventDefault();
      go.disabled = true;
      try {
        await api("POST", `/servers/${id}/datapacks`, { projectId, versionId: plan.versionId });
        d.close();
        await jobDone(api, id, () => id === serverID);
        if (id === serverID) await load();
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
        go.disabled = false;
      }
    };
    d.showModal();
  }

  const results = browser({
    el, form: $("datapack-search"), input: $("datapack-query"), list: $("datapack-results"), more: $("datapack-more"),
    find: (query, offset) => api("GET", `${path()}/search?q=${encodeURIComponent(query)}&offset=${offset}`),
    draw(hit) {
      const add = el("button", { type: "button", className: "btn small primary", textContent: "Add" });
      add.onclick = attempt(() => review(hit.projectId, add));
      return row(el, {
        name: hit.name, icon: hit.icon, text: hit.description,
        details: [[hit.author ? `by ${hit.author}` : "", `${hit.downloads.toLocaleString()} downloads`].filter(Boolean).join(" · ")],
        buttons: [packs?.some((p) => p.projectId === hit.projectId) ? el("small", { textContent: "Added" }) : add],
      });
    },
  });
  const showSide = sides($("panel-datapacks"));

  $("datapack-upload").onclick = () => $("datapack-file").click();
  $("datapack-file").onchange = attempt(async () => {
    const file = $("datapack-file").files[0];
    $("datapack-file").value = "";
    if (!file) return;
    toast(`Uploading ${file.name}…`);
    // The file itself is the body, not JSON.
    const res = await fetch(`/api${path()}/upload?name=${encodeURIComponent(file.name)}`, { method: "POST", body: file });
    if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error ?? `Upload failed (${res.status})`);
    toast(`${file.name} added.`);
    await load();
  });

  return {
    id: "datapacks",
    // Bedrock has add-ons instead, which this doesn't manage.
    allowed: () => !!server && server.kind !== "bedrock",
    // Tells the tab which server is shown, before it is asked if it has one.
    see(s) { server = s; },
    open(s) {
      if (s.id !== serverID) {
        serverID = s.id;
        packs = null;
        failure = "";
        results.clear();
        showSide("installed");
        if (can("content")) results.search();
      }
      server = s;
      busy = !!s.job;
      drawn = "";
      render();
      load();
    },
    update(s) {
      // A job someone else started has finished, such as setup or a restore.
      const finished = busy && !s.job;
      server = s;
      busy = !!s.job;
      if (finished) load();
      else render();
    },
  };
}
