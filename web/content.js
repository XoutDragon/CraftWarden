// The Mods or Plugins tab. Like app.js it uses only the API.
import { browser, jobDone, note, row, sides } from "./browse.js";

export function contentTab({ $, el, api, toast, confirmAction, can, current, curse }) {
  let busy = false;
  let shownFor = ""; // the server the lists belong to
  let items = [];
  let updates = new Map(); // file → newer version
  let loadRequest = 0;

  const base = () => `/servers/${shownFor}/content`;
  const source = () => $("content-source").value;
  const sourceName = () => (source() === "curseforge" ? "CurseForge" : "Modrinth");
  let noun = "mods";
  const label = () => {
    $("content-query").placeholder = `Search ${sourceName()} for ${noun}`;
    $("content-query").setAttribute("aria-label", `Search ${sourceName()}`);
    $("browse-title").textContent = $("content-source").hidden ? `Add from ${sourceName()}` : "Add from";
  };
  const button = (textContent, onclick, extra = "") =>
    el("button", { type: "button", className: `btn small ${extra}`, textContent, onclick });
  const attempt = (fn) => async (e) => {
    const b = e?.currentTarget;
    if (b) b.disabled = true;
    try { await fn(); } catch (err) { toast(err.message); }
    if (b) b.disabled = false;
  };

  const sideText = ({ client }) =>
    client === "required" ? "Players need it too"
      : client === "optional" ? "Players can add it too"
      : client === "unsupported" ? "Players don't need it" : "";

  async function load() {
    const id = shownFor, request = ++loadRequest;
    try {
      const list = await api("GET", `/servers/${id}/content`);
      if (id !== shownFor || request !== loadRequest) return;
      items = list;
      renderList();
      results.redraw(); // what is added is no longer offered
    } catch (err) {
      if (id === shownFor) $("content-list").replaceChildren(note(el, err.message, "error"));
    }
  }

  const stopped = () => ["stopped", "crashed"].includes(current()?.state);

  // force is asked for only when something else needs the file.
  function unlessNeeded(item, verb, run) {
    if (!item.requiredBy.length) return run(false);
    confirmAction({
      title: `${verb} ${item.name}?`,
      body: `${item.requiredBy.join(", ")} needs it and may stop the server from starting without it.`,
      button: `${verb} anyway`, run: () => run(true),
    });
  }

  const toggle = (item) => attempt(async () => {
    const send = async (force) => {
      await api("PATCH", `${base()}/${encodeURIComponent(item.file)}`, { enabled: !item.enabled, force });
      await load();
    };
    if (item.enabled) await unlessNeeded(item, "Disable", send);
    else await send(false);
  });

  const remove = (item) => () => {
    const send = async (force) => {
      await api("DELETE", `${base()}/${encodeURIComponent(item.file)}${force ? "?force=true" : ""}`);
      updates.delete(item.file);
      await load();
    };
    if (item.requiredBy.length) return unlessNeeded(item, "Remove", send);
    confirmAction({
      title: `Remove ${item.name}?`, body: "The file moves to data/trash in CraftWarden's folder.",
      button: "Remove", run: () => send(false),
    });
  };

  function renderList() {
    const s = current();
    if (!s) return;
    const edit = can("content");
    const busy = !!s.job;
    $("content-hint").hidden = !edit || stopped() || !items.length;
    if (!items.length) {
      $("content-list").replaceChildren(note(el, "Nothing added yet."));
      return;
    }
    $("content-list").replaceChildren(...items.map((item) => {
      const detail = [
        item.version,
        item.source === "hand" ? "Added by hand" : item.source === "upload" ? "Uploaded" : item.source === "curseforge" ? "From CurseForge" : "",
        item.optional ? "Optional in the modpack" : item.pack ? "From the modpack" : "",
        item.enabled ? "" : "Disabled",
        sideText(item.side),
      ].filter(Boolean).join(" · ");
      const show = (buttons = []) => row(el, { name: item.name, icon: item.icon, details: [detail, item.file], off: !item.enabled, buttons });
      if (!edit) return show();
      const newer = updates.get(item.file);
      const buttons = [];
      if (newer) {
        const label = newer.versionType === "release" ? newer.version : `${newer.version} (beta)`;
        buttons.push(button(`Update to ${label}`, review(newer.source, newer.projectId, newer.versionId), "primary"));
      }
      buttons.push(button(item.enabled ? "Disable" : "Enable", toggle(item)), button("Remove", remove(item), "danger"));
      // Changing files needs a stopped server; adding doesn't.
      for (const b of buttons) b.disabled = busy || !stopped();
      return show(buttons);
    }));
  }

  async function settle(id) {
    await jobDone(api, id, () => id === shownFor);
    if (id === shownFor) await load();
  }

  // review shows what an install would add before doing it.
  const review = (from, projectId, versionId) => attempt(async () => {
    const id = shownFor;
    const choice = { source: from, projectId, ...(versionId ? { versionId } : {}) };
    const plan = await api("POST", `/servers/${id}/content/plan`, choice);
    const blocked = plan.items.filter((i) => i.blocked);
    const ready = plan.items.filter((i) => !i.blocked);
    const lines = ready.map((i) => {
      let text = `${i.name} ${i.version}`;
      if (i.versionType !== "release") text += ` (${i.versionType}: no release is available)`;
      if (i.dependency) text += ", needed by the others";
      if (i.replaces) text += `, replaces ${i.replaces}`;
      return text;
    });
    const problems = [...plan.conflicts, ...(plan.needsStop ? ["Stop the server first: this replaces files it is using."] : [])];
    const d = $("content-plan-dialog");
    d.querySelector("h2").textContent = plan.items.some((i) => i.replaces) ? "Update" : "Add to this server";
    $("plan-items").replaceChildren(...lines.map((textContent) => el("li", { textContent })));
    $("plan-trust").textContent = "Mods and plugins are programs that run on this computer. Add only ones you trust.";
    $("plan-warnings").replaceChildren(...plan.warnings.map((textContent) => el("li", { textContent })));
    const error = d.querySelector(".error");
    error.textContent = problems.join(" ");
    error.hidden = !problems.length;
    const go = d.querySelector(".buttons button:not([data-close])");
    go.disabled = !!problems.length || !ready.length;
    go.textContent = blocked.length && ready.length ? "Add the others" : "Add";
    $("plan-blocked-note").hidden = !blocked.length;
    $("plan-blocked").replaceChildren(...blocked.map((item) => {
      const link = el("a", { href: item.url, target: "_blank", rel: "noopener", textContent: `${item.name} ${item.version}` });
      const state = el("small", { textContent: item.file });
      const add = button("Upload file", () => {
        const input = $("blocked-file");
        input.onchange = async () => {
          const file = input.files[0];
          input.value = "";
          if (!file) return;
          add.disabled = true;
          error.hidden = true;
          try {
            const where = `source=curseforge&projectId=${item.projectId}&versionId=${item.versionId}`;
            await send(`/api/servers/${id}/content/upload?${where}`, file);
            add.remove();
            state.textContent = `${item.file} added`;
            await load();
          } catch (err) {
            error.textContent = err.message;
            error.hidden = false;
            add.disabled = false;
          }
        };
        input.click();
      });
      return el("li", {}, el("div", {}, link, state), add);
    }));
    d.querySelector("form").onsubmit = async (e) => {
      e.preventDefault();
      go.disabled = true;
      try {
        await api("POST", `/servers/${id}/content`, {
          source: from, projectId, versionId: plan.items[0].versionId, shown: plan.items.map((i) => i.versionId),
        });
        updates = new Map();
        d.close();
        settle(id);
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
        go.disabled = false;
      }
    };
    d.showModal();
  });

  const results = browser({
    el, form: $("content-search"), input: $("content-query"), list: $("search-results"), more: $("search-more"),
    find: (query, offset) => api("GET", `${base()}/search?source=${source()}&q=${encodeURIComponent(query)}&offset=${offset}`),
    draw: (hit) => row(el, {
      name: hit.name, icon: hit.icon, text: hit.description,
      details: [[hit.author ? `by ${hit.author}` : "", `${hit.downloads.toLocaleString()} downloads`, sideText(hit.side)].filter(Boolean).join(" · ")],
      buttons: [items.some((i) => i.projectId === hit.projectId)
        ? el("small", { textContent: "Added" })
        : button("Add", review(source(), hit.projectId), "primary")],
    }),
  });
  const showSide = sides($("panel-content"));
  $("content-source").onchange = () => { label(); results.search(); };
  curse.onChange((keySet) => {
    $("content-source").hidden = !keySet;
    const gone = !keySet && source() !== "modrinth";
    if (gone) $("content-source").value = "modrinth";
    label();
    if (gone && shownFor && can("content")) results.search();
  });

  $("check-updates").onclick = attempt(async () => {
    const id = shownFor;
    const list = await api("GET", `/servers/${id}/content/updates`);
    if (id !== shownFor) return;
    updates = new Map(list.map((u) => [u.file, u]));
    renderList();
    toast(list.length ? `${list.length} can be updated.` : "Everything is up to date.");
  });

  $("upload").onclick = () => $("upload-file").click();
  async function send(url, file) {
    // The file itself is the body, not JSON.
    const res = await fetch(url, { method: "POST", body: file });
    if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error ?? `Upload failed (${res.status})`);
  }

  $("upload-file").onchange = attempt(async () => {
    const file = $("upload-file").files[0];
    $("upload-file").value = "";
    if (!file) return;
    toast(`Uploading ${file.name}…`);
    await send(`/api${base()}/upload?name=${encodeURIComponent(file.name)}`, file);
    toast(`${file.name} added.`);
    await load();
  });

  return {
    // open is called when the tab is shown, render on every change after that.
    open(id) {
      if (id !== shownFor) {
        shownFor = id;
        items = [];
        updates = new Map();
        $("content-list").replaceChildren(note(el, "Loading…"));
        results.clear();
        showSide("installed");
        if (can("content")) results.search();
      }
      load();
    },
    render(s, what) {
      noun = what === "mods" ? "mods" : "plugins";
      label();
      $("panel-content").classList.toggle("alone", !can("content"));
      $("check-updates").hidden = !can("content");
      $("upload").hidden = !can("manage");
      if (s.id !== shownFor) return;
      // A job someone else started has finished.
      if (busy && !s.job) load();
      busy = !!s.job;
      renderList();
    },
  };
}
