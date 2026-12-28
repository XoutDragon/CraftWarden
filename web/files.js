// The Files tab: a server's folder on the left, and what is chosen in it on the
// right. Like app.js it uses only the API.

const maxText = 1 << 20;

// withEnds gives a text its line ends back, as a text box has only \n. A line
// that is as it was in the file keeps its own, and others get the usual one.
function withEnds(text, was) {
  const ends = was.match(/\r\n|\r|\n/g) ?? [];
  const old = was.split(/\r\n|\r|\n/), now = text.split("\n");
  const count = (end) => ends.filter((e) => e === end).length;
  const usual = ["\n", "\r\n", "\r"].reduce((a, b) => (count(b) > count(a) ? b : a));
  let top = 0, bottom = 0;
  while (top < Math.min(old.length, now.length) && old[top] === now[top]) top++;
  while (bottom < Math.min(old.length, now.length) - top && old.at(-1 - bottom) === now.at(-1 - bottom)) bottom++;
  // A line changed in place keeps its end too.
  const same = old.length === now.length;
  const whole = now.map((line, i) => {
    if (i === now.length - 1) return line;
    const from = same || i < top ? i : i >= now.length - bottom ? i - now.length + old.length : -1;
    return line + (ends[from] ?? usual);
  }).join("");
  // Two ends side by side can read as one: \r before an empty line and its \n.
  return whole.replace(/\r\n|\r/g, "\n") === text ? whole : text.replaceAll("\n", usual);
}

export function filesTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }) {
  let serverID = "";
  let server = null; // the latest view of it
  let folder = ""; // the one shown, with slashes; "" is the server's own
  let list = null; // null until listed
  let failure = "";
  let chosen = null; // the entry on the right; null shows the folder
  let text = null; // {text, version, saved} of the chosen file, once opened
  const unsaved = new Map(); // what was being changed on other servers, by id
  let problem = ""; // why it can't be shown
  let request = 0; // so a slow answer for another folder can't win
  let drawn = "";

  // Where the tab is now. What takes a while, or asks first, keeps hold of one:
  // the user can be on another server or in another folder by the end.
  const here = () => {
    const id = serverID, into = folder, name = server?.name ?? "";
    return {
      base: `/servers/${id}/files`,
      join: (file) => (into ? `${into}/${file}` : file),
      words: into ? `the folder ${into} of ${name}` : `the top folder of ${name}`,
      isServer: () => id === serverID,
      isFolder: () => id === serverID && into === folder,
    };
  };
  const at = (path) => `path=${encodeURIComponent(path)}`;
  const join = (name) => here().join(name);
  const parent = (path) => path.split("/").slice(0, -1).join("/");
  const nameOf = (path) => path.split("/").pop();
  const stopped = () => !server?.job && ["stopped", "crashed", "failed"].includes(server?.state);
  const editor = $("file-text");
  const dirty = () => !!text && editor.value !== text.text;
  const size = (n) => (n < 1024 ? `${n} B` : n < 1 << 20 ? `${(n / 1024).toFixed(1)} KB`
    : n < 1 << 30 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${(n / (1 << 30)).toFixed(1)} GB`);
  const when = (t) => new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });

  async function load() {
    const mine = ++request;
    try {
      const got = await api("GET", `${here().base}?${at(folder)}`);
      if (mine !== request) return;
      list = got;
      failure = "";
      const now = got.entries.find((e) => chosen && join(e.name) === chosen.path);
      if (now) Object.assign(chosen, now); // its size, after saving
    } catch (err) {
      if (mine !== request) return;
      // The folder may have been deleted or renamed; look one up.
      if (folder) {
        toast(err.message);
        folder = parent(folder);
        close();
        return load();
      }
      list = null;
      failure = err.message;
    }
    render();
  }

  // leaving asks before unsaved text is lost.
  function leaving(then) {
    if (!dirty()) return then();
    const from = here();
    confirmAction({
      title: `Leave ${nameOf(chosen.path)} without saving?`, body: "Your changes to it will be lost.",
      button: "Leave without saving", run: async () => { if (from.isServer()) { text = null; then(); } },
    });
  }

  function close() {
    chosen = text = null;
    problem = "";
    editor.value = "";
    $("file-status").textContent = "";
  }

  const go = (path) => leaving(() => {
    close();
    folder = path;
    list = null;
    render();
    load();
  });

  const choose = (entry) => leaving(() => {
    close();
    chosen = { ...entry, path: join(entry.name) };
    if (entry.kind === "link") problem = "This is a link to somewhere else. CraftWarden doesn't follow links.";
    else if (entry.kind === "other") problem = "This is not a file that can be opened.";
    else if (entry.size > maxText) problem = "This file is too large to open here. Download it instead.";
    render();
    $("file-name").scrollIntoView({ block: "nearest" });
    if (!problem) read();
  });

  async function read() {
    const mine = chosen;
    try {
      const got = await api("GET", `${here().base}/text?${at(mine.path)}`);
      if (mine !== chosen) return;
      editor.value = got.text;
      text = { text: editor.value, version: got.version, saved: got.text };
    } catch (err) {
      if (mine !== chosen) return;
      problem = err.message;
    }
    render();
  }

  function render() {
    // Rebuild only on change, so buttons keep focus while stats update.
    const key = JSON.stringify([serverID, folder, list, failure, stopped(), chosen, !!text, problem]);
    if (key === drawn) return;
    drawn = key;

    const crumbs = [["", "Server files"]];
    for (const part of folder ? folder.split("/") : []) crumbs.push([[crumbs.at(-1)[0], part].filter(Boolean).join("/"), part]);
    $("file-crumbs").replaceChildren(...crumbs.map(([path, name], i) => {
      const b = el("button", { type: "button", className: "link", textContent: name, onclick: () => go(path) });
      if (i === crumbs.length - 1) b.setAttribute("aria-current", "true");
      return b;
    }));
    const note = (textContent, className = "none") => el("li", { className, textContent });
    const rows = failure ? [note(failure, "error")] : !list ? [note("Loading…")]
      : !list.entries.length ? [note("This folder is empty.")]
        : list.entries.map((e) => {
          const b = el("button", { type: "button", onclick: () => (e.kind === "folder" ? go(join(e.name)) : choose(e)) },
            el("span", { className: "picture" }, el("img", { src: `art/${e.kind === "folder" ? "folder" : e.kind === "link" ? "link" : "file"}.svg`, alt: "" })),
            el("span", { className: "what", textContent: e.name }),
            el("small", { textContent: e.kind === "folder" ? "Folder" : e.kind === "link" ? "Link" : e.kind === "file" ? size(e.size) : "" }));
          if (chosen?.path === join(e.name)) b.setAttribute("aria-pressed", "true");
          return el("li", {}, b);
        });
    if (list?.more) rows.push(note(`Only the first ${list.entries.length} are listed.`));
    $("file-list").replaceChildren(...rows);

    // On the right is a file, or the folder itself.
    const target = chosen?.path ?? folder;
    $("file-name").textContent = target ? nameOf(target) : "Server files";
    $("file-about").textContent = chosen
      ? [chosen.kind === "file" ? size(chosen.size) : "", `Changed ${when(chosen.modified)}`].filter(Boolean).join(", ")
      : "Choose a file to read or change it. They can hold passwords, so only admins see this tab.";
    $("file-download").hidden = chosen?.kind !== "file";
    if (chosen?.kind === "file") $("file-download").href = `/api${here().base}/download?${at(chosen.path)}`;
    $("file-move").hidden = $("file-delete").hidden = !target;
    $("file-move").disabled = $("file-delete").disabled = !stopped();
    $("file-hint").hidden = stopped() || !target;
    $("file-problem").hidden = !problem;
    $("file-problem").textContent = problem;
    $("file-edit").hidden = !text;
  }

  async function save() {
    const file = chosen;
    const value = editor.value;
    const whole = withEnds(value, text.saved);
    $("file-save").disabled = true;
    try {
      const got = await api("PUT", `${here().base}/text`, { path: file.path, text: whole, version: text.version });
      const saved = { text: value, version: got.version, saved: whole };
      for (const [id, kept] of unsaved) {
        if (kept.chosen !== file) continue;
        if (kept.value === value) unsaved.delete(id);
        else kept.text = saved;
      }
      if (file !== chosen) return;
      text = saved;
      $("file-status").textContent = "Saved.";
      load();
    } catch (err) {
      if (file === chosen) $("file-status").textContent = err.message;
    } finally { $("file-save").disabled = false; }
  }
  $("file-edit").onsubmit = (e) => { e.preventDefault(); save(); };
  editor.oninput = () => { $("file-status").textContent = dirty() ? "Not saved yet." : ""; };
  editor.onkeydown = (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); save(); }
  };
  window.addEventListener("beforeunload", (e) => { if (dirty() || unsaved.size) e.preventDefault(); });

  // ask is the dialog for a name.
  function ask({ title, label, help = "", value = "", button, run }) {
    const d = $("file-dialog");
    d.querySelector("h2").textContent = title;
    d.querySelector(".field > span").textContent = label;
    d.querySelector(".field small").textContent = help;
    d.querySelector(".btn.primary").textContent = button;
    const input = d.querySelector("input");
    input.value = value;
    onDialogSubmit(d, () => run(input.value.trim()));
    d.showModal();
    // Only the name, without its ending or the folders before it.
    const start = value.lastIndexOf("/") + 1, dot = value.lastIndexOf(".");
    input.setSelectionRange(start, dot > start ? dot : value.length);
  }

  $("file-new-folder").onclick = () => {
    const to = here();
    ask({ title: "New folder", label: "Name", button: "Make folder", run: async (name) => {
      await api("POST", `${to.base}/folder`, { path: to.join(name) });
      await load();
    } });
  };

  $("file-new").onclick = () => leaving(() => {
    const to = here();
    ask({ title: "New file", label: "Name", button: "Make file", run: async (name) => {
      await api("PUT", `${to.base}/text`, { path: to.join(name), text: "", version: "" });
      await load();
      const made = to.isFolder() && list?.entries.find((e) => e.name === name);
      if (made) choose(made);
    } });
  });

  $("file-move").onclick = () => leaving(() => {
    const at = here(), file = chosen, from = chosen?.path ?? folder;
    ask({
      title: `Rename or move ${nameOf(from)}`, label: "Name", value: from, button: "Rename",
      help: "Put a folder and a slash in front to move it there. The folder has to exist.",
      run: async (to) => {
        await api("PATCH", at.base, { from, to });
        if (at.isFolder() && chosen === file) {
          close();
          folder = file ? parent(to) : to;
        }
        await load();
      },
    });
  });

  $("file-delete").onclick = () => {
    const from = here(), file = chosen, path = chosen?.path ?? folder;
    confirmAction({
      title: `Delete ${nameOf(path)}?`,
      body: `${file ? "It moves" : "The folder and all that is in it move"} to data/trash in CraftWarden's folder. You can get it back from there by hand.`,
      button: "Delete", run: async () => {
        await api("DELETE", `${from.base}?${at(path)}`);
        if (from.isFolder() && chosen === file) {
          if (!file) folder = parent(folder);
          close();
        }
        await load();
      },
    });
  };

  // --- Uploading ---

  async function send(file, to, replace) {
    $("file-progress").textContent = `Uploading ${file.name} to ${to.words}…`;
    try {
      const res = await fetch(`/api${to.base}/upload?${at(to.join(file.name))}${replace ? "&replace=true" : ""}`, { method: "POST", body: file });
      if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error ?? `Upload failed (${res.status})`);
    } finally { $("file-progress").textContent = ""; }
  }

  async function upload(files) {
    const to = here(); // the files go where they were dropped, wherever the user is by then
    const there = new Set(list?.entries.map((e) => e.name));
    const again = files.filter((f) => there.has(f.name));
    const all = async (some, replace) => {
      for (const f of some) await send(f, to, replace);
      await load();
    };
    const fresh = files.filter((f) => !again.includes(f));
    try {
      if (fresh.length) await all(fresh, false);
    } finally {
      if (again.length) confirmAction({
        title: `Replace ${again.length === 1 ? again[0].name : `${again.length} files`}?`,
        body: `${again.length === 1 ? "A file by that name is" : `${again.map((f) => f.name).join(", ")} are`} already in ${to.words}. What is there now moves to data/trash.`,
        button: "Replace", run: () => {
          // The file that is open may be one of them.
          if (to.isServer() && chosen && again.some((f) => to.join(f.name) === chosen.path)) close();
          return all(again, true);
        },
      });
    }
  }

  $("file-upload").onclick = () => $("file-input").click();
  $("file-input").onchange = attempt(async () => {
    const files = [...$("file-input").files];
    $("file-input").value = "";
    if (files.length) await upload(files);
  });
  const drop = $("file-panel");
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add("over"); };
  drop.ondragleave = (e) => { if (!drop.contains(e.relatedTarget)) drop.classList.remove("over"); };
  drop.ondrop = (e) => {
    e.preventDefault();
    drop.classList.remove("over");
    const items = [...e.dataTransfer.items].map((i) => i.webkitGetAsEntry?.());
    if (items.some((i) => i?.isDirectory)) return toast("Drop files, not folders. Make the folder here first, then drop its files into it.");
    const files = [...e.dataTransfer.files];
    if (files.length) attempt(() => upload(files))();
  };

  return {
    id: "files",
    allowed: () => can("files"),
    open(s) {
      if (s.id !== serverID) {
        // Nothing can be asked here, so what isn't saved waits for the user.
        if (dirty()) {
          unsaved.set(serverID, { folder, chosen, text, value: editor.value });
          toast(`Your changes to ${nameOf(chosen.path)} on ${server.name} are not saved. They are still there when you open its Files tab again.`);
        }
        close();
        const mine = unsaved.get(s.id);
        unsaved.delete(s.id);
        serverID = s.id;
        folder = mine?.folder ?? "";
        list = null;
        failure = "";
        if (mine) {
          ({ chosen, text } = mine);
          editor.value = mine.value;
          $("file-status").textContent = "Not saved yet.";
        }
      }
      server = s;
      drawn = "";
      render();
      load();
    },
    update(s) {
      const before = stopped();
      server = s;
      // Starting and stopping change files, and so does a job that just ended.
      if (before !== stopped()) load();
      else render();
    },
  };
}
