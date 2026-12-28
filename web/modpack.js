// Choosing a modpack in the Create a server panel. Like app.js it uses only the
// API, and everything from Modrinth or a pack is written with textContent.

export function modpackPicker({ $, el, api, kindName, curse }) {
  let form;
  let uploadId = "";
  let request = 0; // a slow answer must not replace a newer one
  let filled = ""; // the name we put in, which the next pack may replace

  const create = () => form.querySelector(".buttons button:not([data-close])");
  const active = () => form.elements.from.value === "pack";

  function fail(message) {
    const error = form.querySelector(".error");
    error.textContent = message;
    error.hidden = !message;
  }

  const source = () => $("pack-source").value;
  const from = () => (source() === "curseforge" ? "CurseForge" : "Modrinth");

  curse.onChange((keySet) => {
    $("pack-source-field").hidden = !keySet;
    if (!keySet) $("pack-source").value = "modrinth";
    $("pack-upload").textContent = keySet ? "Or upload a pack file (.mrpack, or a CurseForge .zip)" : "Or upload a .mrpack file";
    $("pack-file").accept = keySet ? ".mrpack,.zip" : ".mrpack";
  });

  function say(text) {
    $("pack-summary").textContent = text;
    $("pack-summary").hidden = !text;
  }

  // Forget the pack that was looked at.
  function clear() {
    uploadId = "";
    if (active()) create().disabled = true;
    $("pack-warnings").replaceChildren();
    showBlocked([]);
    say("");
    fail("");
  }

  // Files CurseForge won't send. Creating waits until each needed one is here.
  let blocked = [];
  let wanted = null;
  const ready = () => !!uploadId && !blocked.some((f) => f.required && !f.supplied);

  function showBlocked(files) {
    blocked = files;
    $("pack-blocked-note").hidden = !files.length;
    $("pack-blocked").replaceChildren(...files.map((f) => {
      const link = el("a", { href: f.url, target: "_blank", rel: "noopener", textContent: f.name });
      const add = el("button", { type: "button", className: "btn small", textContent: "Add file",
        onclick: () => { wanted = f; $("pack-blocked-file").click(); } });
      return el("li", {},
        el("div", {}, link, el("small", { textContent: f.required ? f.fileName : `${f.fileName} (optional)` })),
        f.supplied ? el("small", { textContent: "Added" }) : add);
    }));
    if (active()) create().disabled = !ready();
  }

  $("pack-blocked-file").onchange = async () => {
    const file = $("pack-blocked-file").files[0];
    $("pack-blocked-file").value = "";
    if (!file || !wanted) return;
    const id = uploadId;
    fail("");
    try {
      const pack = await upload(file, `/api/modpacks/${id}/files?name=${encodeURIComponent(file.name)}`);
      if (id === uploadId) showBlocked(pack.blocked);
    } catch (err) {
      if (id === uploadId) fail(err.message);
    }
  };

  // Both ways of getting a pack end here, with what is in it.
  async function look(get) {
    const mine = ++request;
    clear();
    say("Looking at the pack…");
    try {
      const pack = await get();
      if (mine !== request) return;
      uploadId = pack.uploadId;
      say(`${pack.name}: ${kindName(pack.kind)}, Minecraft ${pack.version}. Mods are programs that run on this computer, so add only packs you trust.`);
      $("pack-warnings").replaceChildren(...pack.warnings.map((w) => el("li", { textContent: w })));
      const name = form.elements.name;
      if (!name.value || name.value === filled) name.value = filled = pack.name.slice(0, 40);
      showBlocked(pack.blocked);
    } catch (err) {
      if (mine !== request) return;
      say("");
      fail(err.message);
    }
  }

  async function choose(hit, button) {
    const mine = ++request;
    for (const b of $("pack-results").querySelectorAll("button")) b.setAttribute("aria-pressed", b === button);
    clear();
    $("pack-version-field").hidden = true;
    say("Loading versions…");
    try {
      const where = hit.source;
      const versions = await api("GET", `/modpacks/${encodeURIComponent(hit.projectId)}/versions?source=${where}`);
      if (mine !== request) return;
      if (!versions.length) return say(`${hit.name} has no version CraftWarden can set up.`);
      const select = $("pack-version");
      select.replaceChildren(...versions.map((v) => el("option", {
        value: v.versionId,
        textContent: `${v.version}, Minecraft ${v.minecraft.at(-1) ?? "?"}${v.versionType === "release" ? "" : ` (${v.versionType})`}`,
      })));
      select.value = (versions.find((v) => v.versionType === "release") ?? versions[0]).versionId;
      select.onchange = () => look(() => api("POST", "/modpacks/fetch", { source: where, projectId: hit.projectId, versionId: select.value }));
      $("pack-version-field").querySelector("span").textContent = `Version of ${hit.name}`;
      $("pack-version-field").hidden = false;
      select.onchange();
    } catch (err) {
      if (mine !== request) return;
      say("");
      fail(err.message);
    }
  }

  async function search() {
    const note = (textContent) => $("pack-results").replaceChildren(el("li", { className: "none", textContent }));
    const query = $("pack-query").value.trim();
    const where = source();
    note(`Searching ${from()}…`);
    try {
      const found = await api("GET", `/modpacks/search?source=${where}&q=${encodeURIComponent(query)}`);
      if (query !== $("pack-query").value.trim() || where !== source()) return;
      if (!found.hits.length) return note("No modpacks match.");
      $("pack-results").replaceChildren(...found.hits.map((hit) => {
        const button = el("button", { type: "button" },
          el("strong", { textContent: hit.name }), el("small", { textContent: hit.author ? `${hit.description} By ${hit.author}.` : hit.description }));
        button.onclick = () => choose({ ...hit, source: where }, button);
        return el("li", {}, button);
      }));
    } catch (err) {
      note(err.message);
    }
  }

  async function upload(file, url = "/api/modpacks/upload") {
    const res = await fetch(url, { method: "POST", body: file })
      .catch(() => { throw new Error("The upload did not finish. Check that CraftWarden is still running."); });
    const data = await res.json().catch(() => ({ error: `Upload failed (${res.status})` }));
    if (!res.ok) throw new Error(data.error);
    return data;
  }

  $("pack-search").onclick = search;
  // Another place's results don't belong under this one.
  $("pack-source").onchange = () => {
    request++;
    clear();
    $("pack-results").replaceChildren();
    $("pack-version-field").hidden = true;
  };
  // Enter searches, rather than creating the server.
  $("pack-query").onkeydown = (e) => {
    if (e.key !== "Enter") return;
    e.preventDefault();
    search();
  };
  $("pack-upload").onclick = () => $("pack-file").click();
  $("pack-file").onchange = () => {
    const file = $("pack-file").files[0];
    $("pack-file").value = "";
    if (!file) return;
    $("pack-version-field").hidden = true;
    for (const b of $("pack-results").querySelectorAll("button")) b.setAttribute("aria-pressed", false);
    look(() => upload(file));
  };

  return {
    uploadId: () => (ready() ? uploadId : ""),
    reset(dialogForm) {
      form = dialogForm;
      request++;
      uploadId = "";
      $("pack-results").replaceChildren();
      $("pack-version-field").hidden = true;
      $("pack-warnings").replaceChildren();
      blocked = [];
      $("pack-blocked").replaceChildren();
      $("pack-blocked-note").hidden = true;
      say("");
    },
  };
}
