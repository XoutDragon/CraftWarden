// Sending a world from the user's computer: a .zip, or a folder. The World tab
// and adding a server to a network both use it, and importing a whole server.

async function send(method, url, body) {
  const res = await fetch(`/api${url}`, { method, body });
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({ error: `Upload failed (${res.status})` }));
  if (!res.ok) throw new Error(data.error);
  return data;
}

// sendFile is send for one large file, which says how much has arrived.
function sendFile(url, file, sent) {
  return new Promise((yes, no) => {
    const req = new XMLHttpRequest();
    req.open("POST", `/api${url}`);
    req.upload.onprogress = (e) => sent(e.loaded, e.total);
    req.onerror = req.onabort = () => no(new Error("The upload was cut off. Check that CraftWarden is still running."));
    req.onload = () => {
      let data = null;
      try { data = JSON.parse(req.responseText); } catch { /* not an answer of ours */ }
      if (req.status === 200 && data) yes(data);
      else no(new Error(data?.error ?? `Upload failed (${req.status})`));
    };
    req.send(file);
  });
}

async function walk(entry, prefix, out) {
  if (entry.isFile) {
    out.push([prefix + entry.name, await new Promise((yes, no) => entry.file(yes, no))]);
    return;
  }
  const reader = entry.createReader();
  for (;;) {
    const batch = await new Promise((yes, no) => reader.readEntries(yes, no));
    if (!batch.length) return;
    for (const child of batch) await walk(child, `${prefix}${entry.name}/`, out);
  }
}

// worldUpload wires up the box to drop a world on, its two buttons and their
// inputs. started is called as an upload begins, progress with what it is doing
// and, where that is known, how many bytes of how many are done, found with the worlds that were in it, and failed with why it did not work. It
// returns run, for a world that comes some other way, and forget. to, types and
// otherwise are for something else than a world.
export function worldUpload({ drop, pickZip, pickFolder, zip, folder, started, progress, found, failed,
  to = "/world-uploads", types = [".zip"], otherwise = "Drop a world's folder, or a .zip of it." }) {
  let latest = 0; // so that an upload that was replaced can't answer

  async function run(upload) {
    const mine = ++latest;
    const say = (text, done, total) => { if (mine === latest) progress(text, done, total); };
    started();
    try {
      const view = await upload(say);
      say("");
      if (mine === latest) found(view);
    } catch (err) {
      say("");
      if (mine === latest) failed(err.message);
    }
  }

  const uploadZip = (file) => run((say) => {
    say(`Uploading ${file.name}…`, 0, file.size);
    return sendFile(to, file, (done, total) => (done < total ? say(`Uploading ${file.name}…`, done, total) : say(`Unpacking ${file.name}…`)));
  });

  // files are [path, File] pairs.
  const uploadFolder = (files) => run(async (say) => {
    const { uploadId } = await send("POST", `${to}/folder`);
    const total = files.reduce((sum, [, file]) => sum + file.size, 0);
    let i = 0, done = 0;
    for (const [name, file] of files) {
      say(`Uploading file ${++i} of ${files.length}…`, done, total);
      await send("POST", `/world-uploads/${uploadId}/files?path=${encodeURIComponent(name)}`, file);
      done += file.size;
    }
    say("Looking at what arrived…");
    return send("POST", `${to}/${uploadId}/done`);
  });

  pickZip.onclick = () => zip.click();
  pickFolder.onclick = () => folder.click();
  zip.onchange = () => {
    const file = zip.files[0];
    zip.value = "";
    if (file) uploadZip(file);
  };
  folder.onchange = () => {
    const files = [...folder.files].map((f) => [f.webkitRelativePath, f]);
    folder.value = "";
    if (files.length) uploadFolder(files);
  };
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add("over"); };
  drop.ondragleave = () => drop.classList.remove("over");
  drop.ondrop = async (e) => {
    e.preventDefault();
    drop.classList.remove("over");
    const entry = e.dataTransfer.items[0]?.webkitGetAsEntry?.();
    const file = e.dataTransfer.files[0];
    if (entry?.isDirectory) {
      const out = [];
      await walk(entry, "", out);
      uploadFolder(out);
    } else if (types.some((t) => file?.name.toLowerCase().endsWith(t))) uploadZip(file);
    else failed(otherwise);
  };
  // forget drops the answer of an upload that is under way.
  return { run, forget: () => { latest++; } };
}
