// The Update button and its dialog. Like app.js it uses only the API, and names
// from Modrinth are written with textContent.

export function safeUpdater({ $, el, api, can, current }) {
  let shownFor = ""; // the server the button is about
  let options = null;
  let request = 0; // a slow answer must not replace a newer one
  let wasBusy = false;

  const dialog = $("update-dialog");
  const form = dialog.querySelector("form");
  const error = dialog.querySelector(".error");
  const go = dialog.querySelector("button[type=submit]");
  const choice = $("update-version");

  const fail = (message) => {
    error.textContent = message;
    error.hidden = !message;
  };

  const newer = (o) => !!o && (o.pack ? o.pack.versions.length > 0 : o.minecraft.length > 0 || !!o.loader || o.content > 0);

  function draw() {
    const s = current();
    $("safe-update").hidden = !s || s.id !== shownFor || !newer(options) || !!s.job || ["installing", "failed"].includes(s.state);
  }

  async function ask(id) {
    const mine = ++request;
    options = null;
    draw();
    try {
      const got = await api("GET", `/servers/${id}/updates`);
      if (mine !== request) return;
      options = got;
    } catch { /* no button; the Mods tab and the console say what is wrong */ }
    draw();
  }

  let checked = null; // what the dialog shows
  let checking = 0;

  const statusText = {
    ready: (i) => `New version ${i.newVersion}`,
    unchanged: () => "Stays as it is",
    missing: (i) => i.note.charAt(0).toUpperCase() + i.note.slice(1),
    added: (i) => (i.neededBy.length ? `Added: needed by ${i.neededBy.join(", ")}` : "Added by the modpack"),
    removed: () => "No longer in the modpack",
  };

  const picks = () => [...$("update-items").querySelectorAll("select")];

  // Missing files are never turned off without being told to.
  function ready() {
    const unsupplied = blocked.some((f) => f.required && !f.supplied);
    go.disabled = !checked || picks().some((c) => !c.value) || unsupplied;
    if (checked) {
      const missing = checked.items.filter((i) => i.status === "missing").length;
      $("update-status").textContent = missing
        ? `${missing} ${missing === 1 ? "file needs" : "files need"} a choice before updating to Minecraft ${checked.version}.`
        : unsupplied ? `Updating to Minecraft ${checked.version} needs files from you, listed below.`
          : `Ready to update to Minecraft ${checked.version}.`;
    }
    $("update-loss").hidden = !picks().some((c) => c.value === "disable" && !c.dataset.absent);
  }

  // Files of a CurseForge pack that only people may download. Updating waits
  // until each needed one is here.
  let blocked = [];
  let wanted = null;

  function showBlocked(files) {
    blocked = files ?? [];
    $("update-blocked-note").hidden = !blocked.length;
    $("update-blocked").replaceChildren(...blocked.map((f) => el("li", {},
      el("div", {}, el("a", { href: f.url, target: "_blank", rel: "noopener", textContent: f.name }),
        el("small", { textContent: f.required ? f.fileName : `${f.fileName} (optional)` })),
      f.supplied ? el("small", { textContent: "Added" })
        : el("button", { type: "button", className: "btn small", textContent: "Add file", ariaLabel: `Add ${f.fileName}`,
          onclick: () => { wanted = f; $("update-blocked-file").click(); } }))));
    ready();
  }

  $("update-blocked-file").onchange = async () => {
    const file = $("update-blocked-file").files[0], id = checked?.checkId;
    $("update-blocked-file").value = "";
    if (!file || !wanted || !id) return;
    fail("");
    try {
      const res = await fetch(`/api/servers/${shownFor}/updates/files?checkId=${id}&name=${encodeURIComponent(file.name)}`, { method: "POST", body: file })
        .catch(() => { throw new Error("The upload did not finish. Check that CraftWarden is still running."); });
      const data = await res.json().catch(() => ({ error: `Upload failed (${res.status})` }));
      if (!res.ok) throw new Error(data.error);
      if (id === checked?.checkId) showBlocked(data.blocked);
    } catch (err) {
      if (id === checked?.checkId) fail(err.message);
    }
  };

  function row(item) {
    // Datapacks are listed with the mods, and can always be left as they are.
    const datapack = item.file.startsWith("datapacks/");
    const detail = [datapack && item.status !== "missing" ? "Datapack" : "", statusText[item.status](item),
      item.status === "missing" ? "" : item.note,
      blocked.some((f) => !f.required && f.fileName === item.file) ? "only if you add its file below" : ""].filter(Boolean).join(" · ");
    const li = el("li", { className: item.status },
      el("div", { className: "what" }, el("strong", { textContent: item.name }), el("small", { textContent: detail })));
    const choices = {
      missing: [["", "Choose…"], ["disable", "Turn it off"], ...(item.mayKeep ? [["keep", "Keep it on"]] : [])],
      added: item.takenOut ? [["disable", "Leave it off"], ["add", "Add it again"]] : [],
      ready: item.mayKeep ? [["update", "Update it"], ["keep", "Keep the version it has"]] : [],
    }[item.status] ?? [];
    if (!choices.length) return li;
    const select = el("select", { ariaLabel: `What to do with ${item.name}`, onchange: ready },
      ...choices.map(([value, textContent]) => el("option", { value, textContent })));
    select.dataset.file = item.file;
    if (item.takenOut) select.dataset.absent = "true"; // turning it off takes nothing away
    li.append(select);
    return li;
  }

  // check looks at the version chosen, or finds the newest that fits.
  async function check(find) {
    const mine = ++checking;
    checked = null;
    showBlocked([]);
    fail("");
    $("update-items").replaceChildren();
    $("update-warnings").replaceChildren();
    $("update-status").textContent = find ? "Looking for the newest version everything here is ready for. With many mods this can take a minute…" : "Checking…";
    $("update-holding").textContent = "";
    choice.disabled = find;
    const body = find ? {} : options.pack ? { packVersionId: choice.value } : { version: choice.value };
    try {
      const got = await api("POST", `/servers/${shownFor}/updates/check`, body);
      if (mine !== checking) return;
      choice.disabled = false;
      checked = got;
      showBlocked(got.blocked);
      if (find) choice.value = got.packVersionId || got.version;
      $("update-holding").textContent = (got.holding ?? []).join(" ");
      // What needs a choice comes first.
      const rank = (i) => (i.status === "missing" ? 0 : i.takenOut ? 1 : 2);
      const items = [...got.items].sort((a, b) => rank(a) - rank(b));
      $("update-items").replaceChildren(...items.map(row));
      $("update-warnings").replaceChildren(...got.warnings.map((textContent) => el("li", { textContent })));
      ready();
    } catch (err) {
      if (mine !== checking) return;
      choice.disabled = false;
      $("update-status").textContent = "";
      fail(err.message);
    }
  }

  $("safe-update").onclick = () => {
    const o = options;
    const choices = o.pack
      ? o.pack.versions.map((v) => [v.versionId, `${v.version}, Minecraft ${v.minecraft.at(-1) ?? "?"}${v.versionType === "release" ? "" : ` (${v.versionType})`}`])
      : [...o.minecraft.map((v) => [v, `Minecraft ${v}`]),
        ...(o.loader || o.content ? [[o.current, `Stay on Minecraft ${o.current}, update the rest`]] : [])];
    choice.replaceChildren(...choices.map(([value, textContent]) => el("option", { value, textContent })));
    $("update-choice").textContent = o.pack ? `Version of ${o.pack.name}` : "Update to";
    dialog.showModal();
    check(true);
  };
  choice.onchange = () => check(false);

  form.onsubmit = async (e) => {
    e.preventDefault();
    go.disabled = true;
    fail("");
    const chosen = (value) => picks()
      .filter((c) => c.value === value).map((c) => c.dataset.file);
    try {
      await api("POST", `/servers/${shownFor}/updates`,
        { checkId: checked.checkId, disable: chosen("disable"), keep: chosen("keep") });
      dialog.close();
    } catch (err) {
      fail(err.message);
      go.disabled = false;
    }
  };

  return {
    // Called on every change to the server shown.
    render(s) {
      if (!can("content")) return;
      // A Bedrock server has its own button, in bedrock.js.
      if (s.kind === "bedrock") {
        $("safe-update").hidden = true;
        shownFor = "";
        return;
      }
      if (s.id !== shownFor) {
        shownFor = s.id;
        wasBusy = !!s.job;
        if (!["installing", "failed"].includes(s.state)) ask(s.id);
        else options = null;
      } else if (wasBusy && !s.job) {
        // An update or a restore may have changed what is newer.
        wasBusy = false;
        ask(s.id);
      }
      wasBusy = !!s.job;
      draw();
    },
  };
}
