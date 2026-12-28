// Bringing a server from another panel, or from a plain folder, in the Create a
// server panel. Everything read from it is written with textContent.

import { worldUpload } from "./worldupload.js";

const numbers = (v) => v.split(".").map(Number);
function older(a, b) {
  const x = numbers(a), y = numbers(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    if ((x[i] ?? 0) !== (y[i] ?? 0)) return (x[i] ?? 0) < (y[i] ?? 0);
  }
  return false;
}

export function serverImport({ $, el, api, kindName, kinds }) {
  let form, found = null, changed = () => {};
  let filled = ""; // the name we put in, which the next one may replace
  let asked = 0; // a slow list of versions must not replace a newer one

  function fail(message) {
    const error = form.querySelector(".error");
    error.textContent = message;
    error.hidden = !message;
  }

  function show(view) {
    found = view;
    $("import-found").hidden = !view;
    $("import-version").replaceChildren();
    changed();
  }

  const kind = () => found.kind || $("import-kind").value;

  async function versions() {
    const mine = ++asked;
    const select = $("import-version"), had = found.version;
    select.replaceChildren(el("option", { value: "", textContent: "Loading versions…" }));
    changed();
    try {
      let list = await api("GET", `/versions?kind=${encodeURIComponent(kind())}`);
      if (mine !== asked) return;
      const known = kind() !== "bedrock" && /^\d+(\.\d+)+$/.test(had);
      if (known) list = list.filter((v) => !older(v, had));
      select.replaceChildren(...list.map((v) => el("option", { value: v, textContent: v })));
      let about = "";
      if (!list.length) about = `Its world was saved by Minecraft ${had}, which CraftWarden can't set up for ${kindName(kind())} yet.`;
      else if (known && list.includes(had)) select.value = had;
      else if (known) {
        select.value = list.at(-1);
        about = `CraftWarden can't set up ${kindName(kind())} for Minecraft ${had}. In a newer version its world is converted, and its mods or plugins may need updating.`;
      } else if (kind() !== "bedrock") about = "CraftWarden couldn't tell which version it ran. Choose the same one: a newer version converts the world for good.";
      $("import-version-about").textContent = about;
    } catch (err) {
      if (mine !== asked) return;
      select.replaceChildren();
      fail(err.message);
    }
    changed();
  }
  $("import-kind").onchange = versions;

  const uploads = worldUpload({
    drop: $("import-drop"), pickZip: $("import-pick-zip"), pickFolder: $("import-pick-folder"),
    zip: $("import-zip"), folder: $("import-folder"),
    to: "/server-imports", types: [".zip", ".tar.gz", ".tgz", ".tar"], otherwise: "Drop a server's folder, or a .zip or .tar.gz of it.",
    started() { asked++; fail(""); show(null); },
    progress: (text) => { $("import-progress").textContent = text; },
    failed: fail,
    found(view) {
      show(view);
      const type = view.kind ? `${kindName(view.kind)} server` : "server";
      $("import-about").textContent = view.whole
        ? `Found a ${type}${view.version ? ` with a world from Minecraft ${view.version}` : ""}.${view.kind === "vanilla" ? " Data packs can run commands on it" : view.kind === "bedrock" ? " Behavior packs can run scripts on it" : " Mods and plugins are programs that run on this computer"}, so import only servers you trust.`
        : `Found a world${view.version ? ` from Minecraft ${view.version}` : ""}, without a server's files. A new server is made for it.`;
      $("import-notes").replaceChildren(...view.notes.map((textContent) => el("li", { textContent })));
      $("import-kind-field").hidden = !!view.kind;
      $("import-kind-field").querySelector("span").textContent = view.whole ? "Type it was" : "Type";
      $("import-kind").replaceChildren(...kinds().filter((k) => !k.unavailable && k.id !== "bedrock")
        .map((k) => el("option", { value: k.id, textContent: k.name })));
      const name = form.elements.name;
      if (!name.value || name.value === filled) name.value = filled = view.name;
      versions();
    },
  });

  function look() {
    const path = $("import-path").value.trim();
    if (!path) return fail("Enter the folder first.");
    uploads.run((say) => {
      say("Copying the server. A large one takes a while…");
      return api("POST", "/server-imports/copy", { path });
    });
  }
  $("import-look").onclick = look;
  // Enter looks, rather than creating the server.
  $("import-path").onkeydown = (e) => {
    if (e.key !== "Enter") return;
    e.preventDefault();
    look();
  };

  return {
    ready: () => !!found && !!$("import-version").value,
    takesMemory: () => found?.kind !== "bedrock",
    choice: () => ({ kind: kind(), version: $("import-version").value, import: { uploadId: found.uploadId } }),
    reset(dialogForm, onChange) {
      form = dialogForm;
      changed = onChange;
      uploads.forget();
      asked++;
      filled = "";
      $("import-progress").textContent = "";
      show(null);
    },
  };
}
