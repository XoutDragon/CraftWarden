// The World tab: the world a server has, and importing a map before there is
// one. Like app.js it uses only the API.
import { browser, row } from "./browse.js";
import { worldUpload } from "./worldupload.js";

// Worlds are searched for on CurseForge, which has an API for that.
// minecraftmaps.com asks that no program reads it, so its search opens in the
// browser and the map comes back as a file.
const searchFor = (version) => `https://www.minecraftmaps.com/search?versions=${encodeURIComponent(version)}`;

export function worldTab({ $, el, api, can, toast, attempt, curse }) {
  let serverID = "";
  let server = null; // the latest view of it
  let world = null; // null until asked
  let failure = "";
  let upload = null; // the map that has arrived
  let importing = false;
  let was = ""; // the state when the world was last asked for
  let request = 0;
  let keySet = false; // for CurseForge

  let fetching = ""; // the project being downloaded
  const refused = new Map(); // why a project could not be had, by its id
  let searched = ""; // the server and version the results are for

  const stopped = () => !server?.job && ["stopped", "crashed"].includes(server?.state);
  const stateNow = () => `${server?.state}/${!!server?.job}`;
  const chosen = () => upload?.worlds[$("map-which").value];

  async function load() {
    const mine = ++request;
    was = stateNow();
    try {
      const got = await api("GET", `/servers/${serverID}/world`);
      if (mine !== request) return;
      world = got;
      failure = "";
    } catch (err) {
      if (mine !== request) return;
      world = null;
      failure = err.message;
    }
    render();
  }

  function render() {
    const has = !!world?.exists;
    $("world-title").textContent = has ? world.name || world.folder : world ? "No world yet" : "";
    $("world-detail").textContent = !world ? failure || "Loading…"
      : has ? [`In the folder ${world.folder}.`, world.version ? `Last saved by Minecraft ${world.version}.` : ""].filter(Boolean).join(" ")
        : `Minecraft makes a new one in the folder ${world.folder} when the server first starts, unless you import a map before that.`;
    $("world-detail").className = failure ? "error" : "hint";
    const blocked = world?.blocked ?? "";
    const open = can("manage") && !!world && !blocked;
    $("map-panel").hidden = !can("manage") || !world;
    $("map-blocked").hidden = !blocked;
    $("map-blocked").textContent = blocked && `${blocked[0].toUpperCase()}${blocked.slice(1)}.`;
    $("map-steps").hidden = !open;
    $("map-search").href = searchFor(server.version);
    $("map-version").options[0].textContent = `For ${server.version}`;
    if (open && keySet && searched !== `${serverID}/${server.version}`) {
      searched = `${serverID}/${server.version}`;
      results.search();
    }
    $("map-choice").hidden = !world?.canStopCommandBlocks;
    $("map-always").hidden = !!world?.canStopCommandBlocks;
    $("map-found").hidden = !upload;
    $("map-stop").hidden = !upload || stopped() || importing;
    $("map-import").disabled = !upload || !stopped() || importing;
  }

  function fail(text) {
    $("map-error").textContent = text;
    $("map-error").hidden = !text;
  }

  function choose() {
    const w = chosen();
    $("map-about").textContent = [w.version ? `Saved by Minecraft ${w.version}.` : "Saved by an old Minecraft.",
      w.version !== server.version ? `It is converted to ${server.version} when the server first starts, and can't go back.` : ""].filter(Boolean).join(" ");
    $("map-packs").hidden = !w.dataPacks.length;
    $("map-packs").querySelector("div").replaceChildren(...w.dataPacks.map((p) =>
      el("label", { className: "check" }, el("input", { type: "checkbox", checked: true, value: p }), ` ${p}`)));
  }
  $("map-which").onchange = choose;

  const uploads = worldUpload({
    drop: $("map-drop"), pickZip: $("map-pick-zip"), pickFolder: $("map-pick-folder"), zip: $("map-zip"), folder: $("map-folder"),
    started() { upload = null; fail(""); render(); },
    progress: (text) => { $("map-progress").textContent = text; },
    failed: fail,
    found(view) {
      upload = view;
      $("map-which").replaceChildren(...view.worlds.map((w, i) =>
        el("option", { value: i, textContent: w.name || w.path || "The uploaded world" })));
      choose();
      render();
    },
  });

  // --- Finding one on CurseForge ---

  const results = browser({
    el, form: $("map-find"), input: $("map-query"), list: $("map-results"), more: $("map-more"),
    find: (query, offset) => api("GET",
      `/worlds/search?q=${encodeURIComponent(query)}&offset=${offset}${$("map-version").value ? `&version=${encodeURIComponent(server.version)}` : ""}`),
    draw(hit) {
      const page = (textContent, className) => el("a", { href: hit.page, target: "_blank", rel: "noopener noreferrer", textContent, className });
      const li = row(el, {
        name: hit.name, icon: "art/earth.svg", text: hit.description,
        details: [[hit.author && `by ${hit.author}`, `${hit.downloads.toLocaleString()} downloads`].filter(Boolean).join(" · "),
          hit.byHand ? "Its author only allows downloading it on CurseForge. Add the .zip below." : ""],
        buttons: hit.byHand ? [page("Open CurseForge", "btn small")] : [page("Details", "btn small"),
          el("button", { type: "button", className: "btn small primary", disabled: !!fetching,
            textContent: fetching === hit.projectId ? "Downloading…" : "Choose", onclick: () => fetchMap(hit) })],
      });
      // Said here, as the rest of the page can be out of sight.
      if (refused.has(hit.projectId)) li.append(el("p", { className: "error", role: "alert", textContent: refused.get(hit.projectId) }));
      return li;
    },
  });
  $("map-version").onchange = () => results.search();
  curse.onChange((set) => {
    keySet = set;
    $("map-find").hidden = $("map-results").hidden = !set;
    $("map-key").hidden = set;
    searched = "";
    results.clear();
    if (server && serverID) render();
  });
  $("map-add-key").onclick = () => $("curse-link").click();

  async function fetchMap(hit) {
    const id = serverID;
    fetching = hit.projectId;
    refused.clear();
    results.redraw();
    await uploads.run(async (say) => {
      say(`Downloading and unpacking ${hit.name}. A large map takes a while…`);
      try {
        return await api("POST", `/servers/${id}/world/fetch`, { projectId: hit.projectId });
      } catch (err) {
        refused.set(hit.projectId, `${hit.name} could not be used: ${err.message}.`);
        throw err;
      }
    });
    if (id === serverID && refused.size) fail("");
    fetching = "";
    results.redraw();
    if (id !== serverID) toast(`${hit.name} was not kept, as you opened another server. Choose it again to import it.`);
    else if (upload) $("map-found").scrollIntoView({ block: "nearest" });
  }

  $("map-import").onclick = attempt(async () => {
    const id = serverID;
    importing = true;
    fail("");
    render();
    try {
      await api("POST", `/servers/${id}/world`, {
        uploadId: upload.uploadId, world: chosen().path, commandBlocks: !world.canStopCommandBlocks || $("map-commands").checked,
        skipPacks: [...$("map-packs").querySelectorAll("input:not(:checked)")].map((i) => i.value),
      });
      toast("The map is in place. Start the server to play it.");
      if (id === serverID) upload = null;
    } catch (err) {
      if (id === serverID) fail(err.message);
    } finally { importing = false; }
    if (id === serverID) await load();
  });

  return {
    id: "world",
    // Bedrock keeps its worlds another way, which this doesn't manage.
    allowed: () => !!server && server.kind !== "bedrock",
    see(s) { server = s; },
    open(s) {
      if (s.id !== serverID) {
        serverID = s.id;
        uploads.forget();
        results.clear();
        refused.clear();
        searched = "";
        world = upload = null;
        failure = "";
        $("map-progress").textContent = "";
        $("map-commands").checked = true;
        fail("");
      }
      server = s;
      render();
      load();
    },
    update(s) {
      server = s;
      // A first start makes the world, and a restore can bring one.
      if (was !== stateNow()) load();
      else render();
    },
  };
}
