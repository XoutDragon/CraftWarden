// The Backups tab. app.js hands over what it needs when the tab is made.

const reasons = { manual: "Made by hand", schedule: "Scheduled", update: "Before an update" };
const intervals = [[1, "Every hour"], [3, "Every 3 hours"], [6, "Every 6 hours"],
  [12, "Every 12 hours"], [24, "Daily"], [72, "Every 3 days"], [168, "Weekly"]];
const local = "local";

export function backupsTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }) {
  let serverID = "";
  let server = null; // the latest view of it
  let backups = [];
  let plans = [];
  let destinations = []; // admins only
  let busy = false; // a job was running when we last looked
  let request = 0; // so a slow answer for another server can't win
  let drawn = "";
  let timer = 0;

  const path = () => `/servers/${serverID}`;
  const when = (t) => new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  const size = (mb) => (mb < 1024 ? `${mb} MB` : `${(mb / 1024).toFixed(1)} GB`);
  const restorable = () => !server?.job && ["stopped", "crashed"].includes(server?.state);
  const often = (hours) => intervals.find(([h]) => h === hours)?.[1] ?? `Every ${hours} hours`;
  const button = (text, onclick, extra = {}) =>
    el("button", { type: "button", className: "btn small", textContent: text, onclick, ...extra });
  const danger = (text, onclick) => button(text, onclick, { className: "btn small danger" });
  const none = (text) => el("li", { className: "none", textContent: text });
  const item = (title, lines, buttons) => el("li", {},
    el("div", {}, el("strong", { textContent: title }),
      ...lines.filter(Boolean).map(([textContent, className = ""]) => el("small", { textContent, className }))),
    ...buttons);

  async function load() {
    const mine = ++request;
    clearTimeout(timer);
    try {
      const [list, planned, dests] = await Promise.all([
        api("GET", `${path()}/backups`), api("GET", `${path()}/backup-plans`),
        can("manage") ? api("GET", "/backup-destinations") : [],
      ]);
      if (mine !== request) return;
      backups = list;
      plans = planned;
      destinations = dests;
      render();
      // Copies are sent after the job is over, so look again while one waits.
      if (plans.some((p) => p.waiting)) timer = setTimeout(() => { if (!$("panel-backups").hidden) load(); }, 3000);
    } catch (err) {
      if (mine === request) toast(err.message);
    }
  }

  function render() {
    $("restore-hint").hidden = !can("restore") || restorable() || !backups.length;
    $("backup-download").hidden = !can("restore") || server?.job?.step !== "Downloading the backup";
    $("add-plan").hidden = !can("restore");
    $("destinations").hidden = !can("manage");
    // Rebuild only on change, so buttons keep focus while stats update.
    const key = JSON.stringify([serverID, restorable(), !!server?.job, backups, plans, destinations]);
    if (key === drawn) return;
    drawn = key;
    renderPlans();
    renderBackups();
    renderDestinations();
  }

  function renderPlans() {
    $("plan-list").replaceChildren(...(plans.length ? plans.map((p) => {
      let next = "Off";
      if (p.enabled) next = new Date(p.next) > new Date() ? `Next ${when(p.next)}` : "Due when the server has changed";
      const buttons = [];
      if (can("backup")) buttons.push(button("Run now", attempt(async () => {
        await api("POST", `${path()}/backup-plans/${p.id}/run`);
        load();
      }), { disabled: !!server?.job }));
      if (can("restore")) buttons.push(button("Edit", () => editPlan(p)), danger("Delete", () => deletePlan(p)));
      return item(p.name, [
        [`${often(p.everyHours)}, keeps ${p.keep}, on ${p.destinationName}`],
        [`${p.lastGood ? `Last good backup ${when(p.lastGood)}` : "No backup yet"}. ${next}.`],
        p.waiting && !p.problem && ["Sending a copy."],
        p.problem && [`Problem since ${when(p.since)}: ${p.problem}.`, "problem"],
      ], buttons);
    }) : [none("No backup plans. Add one to back up automatically.")]));
  }

  function renderBackups() {
    if (!backups.length) {
      $("backup-list").replaceChildren(none("No backups yet."));
      return;
    }
    $("backup-list").replaceChildren(...backups.map((b) => {
      const here = b.places.some((p) => p.id === local);
      const buttons = !can("restore") ? [] : [
        button("Restore", () => restore(b), { disabled: !restorable() }),
        ...(here ? [el("a", { className: "btn small", textContent: "Download",
          href: `/api${path()}/backups/${b.id}/file`, download: "" })] : []),
        ...b.places.map((p) => danger(b.places.length === 1 ? "Delete" : `Delete from ${p.name}`, () => remove(b, p))),
      ];
      const plan = b.plans.length ? ` by ${b.plans.map((p) => p.name).join(" and ")}` : "";
      return item(when(b.created), [
        [`${reasons[b.reason] ?? b.reason}${plan}, Minecraft ${b.version}, ${size(b.sizeMB)}`],
        [`On ${b.places.map((p) => p.name).join(" and ")}${b.waiting.length ? `; not yet sent to ${b.waiting.join(" and ")}` : ""}`],
      ], buttons);
    }));
  }

  function renderDestinations() {
    $("destination-list").replaceChildren(...(destinations.length ? destinations.map((d) =>
      item(d.name, [[d.type === "ssh" ? `${d.user}@${d.host}: ${d.path}` : d.path]], [
        button("Test", attempt(async () => {
          await api("POST", `/backup-destinations/${d.id}/test`);
          toast(`${d.name} works.`);
        })),
        button("Unlisted backups", attempt(() => others(d))),
        button("Edit", () => editDestination(d)),
        danger("Remove", () => confirmAction({
          title: `Remove ${d.name}?`, body: "What is in the folder stays there.", button: "Remove destination",
          run: async () => { await api("DELETE", `/backup-destinations/${d.id}`); load(); },
        })),
      ])) : [none("No destinations yet. Plans can save to this computer without one.")]));
  }

  // --- Dialogs ---

  function editPlan(p) {
    const d = $("plan-dialog");
    const f = d.querySelector("form").elements;
    d.querySelector("h2").textContent = p ? "Change backup plan" : "Add backup plan";
    f.name.value = p?.name ?? "";
    const places = [{ id: local, name: "This computer" }, ...destinations];
    // Only admins are told of every destination; the plan keeps its own.
    if (p && !places.some((x) => x.id === p.destination)) places.push({ id: p.destination, name: p.destinationName });
    f.destination.replaceChildren(...places.map((x) =>
      el("option", { value: x.id, textContent: x.name, selected: x.id === (p?.destination ?? local) })));
    const hours = p?.everyHours ?? 24;
    const listed = intervals.some(([h]) => h === hours);
    f.every.replaceChildren(...[...intervals, [0, "Other"]].map(([h, label]) =>
      el("option", { value: h, textContent: label, selected: listed ? h === hours : h === 0 })));
    f.hours.value = hours;
    const other = () => {
      const show = f.every.value === "0";
      d.querySelector("[data-hours]").hidden = !show;
      f.hours.required = show;
    };
    f.every.onchange = other;
    other();
    f.keep.value = p?.keep ?? 7;
    f.enabled.checked = p?.enabled ?? true;
    const at = path();
    onDialogSubmit(d, async () => {
      await api(p ? "PUT" : "POST", p ? `${at}/backup-plans/${p.id}` : `${at}/backup-plans`, {
        name: f.name.value, destination: f.destination.value,
        everyHours: Number(f.every.value === "0" ? f.hours.value : f.every.value),
        keep: Number(f.keep.value), enabled: f.enabled.checked,
      });
      load();
    });
    d.showModal();
  }

  function deletePlan(p) {
    const d = $("plan-delete-dialog");
    const f = d.querySelector("form").elements;
    d.querySelector("h2").textContent = `Delete the plan ${p.name}?`;
    f.backups.checked = false;
    d.querySelector("[data-with]").hidden = !p.backups;
    d.querySelector("[data-with] span").textContent =
      `Also delete its ${p.backups === 1 ? "one backup" : `${p.backups} backups`} for good`;
    const url = `${path()}/backup-plans/${p.id}`;
    onDialogSubmit(d, async () => {
      await api("DELETE", url + (f.backups.checked ? "?backups=delete" : ""));
      load();
    });
    d.showModal();
  }

  function editDestination(x) {
    const d = $("destination-dialog");
    const form = d.querySelector("form");
    const f = form.elements;
    const shown = d.querySelector("[data-fingerprint]");
    let accepted = x?.hostKey ?? ""; // the other computer's key the person has seen
    d.querySelector("h2").textContent = x ? "Change destination" : "Add destination";
    f.type.value = x?.type ?? "folder";
    f.name.value = x?.name ?? "";
    f.path.value = x?.path ?? "";
    f.host.value = x?.host ?? "";
    f.port.value = x?.port ?? 22;
    f.user.value = x?.user ?? "";
    shown.hidden = true;
    const typed = async () => {
      const ssh = f.type.value === "ssh";
      d.querySelector("[data-ssh]").hidden = !ssh;
      for (const input of [f.host, f.port, f.user]) input.required = ssh;
      d.querySelector("[data-folder-help]").textContent = ssh
        ? "On the other computer, and already there. A full path, or one inside the user's home folder such as backups."
        : "Its full path on the computer that runs CraftWarden, such as D:\\Backups or /mnt/disk/backups. On Windows use \\\\computer\\share for a network drive, not a drive letter.";
      if (ssh && !f.key.value) f.key.value = (await api("GET", "/backup-ssh/key")).publicKey;
    };
    const retype = attempt(typed);
    f.type.onchange = retype;
    // A key seen at one address says nothing about another.
    f.host.oninput = f.port.oninput = () => { accepted = ""; shown.hidden = true; };
    d.querySelector("[data-copy]").onclick = attempt(async () => {
      f.key.select();
      if (!navigator.clipboard) return toast("Press Ctrl+C to copy the key.");
      await navigator.clipboard.writeText(f.key.value);
      toast("Key copied.");
    });
    onDialogSubmit(d, async () => {
      const body = { name: f.name.value, type: f.type.value, path: f.path.value };
      if (body.type === "ssh") {
        Object.assign(body, { host: f.host.value.trim(), port: Number(f.port.value), user: f.user.value.trim() });
        const found = await api("POST", "/backup-ssh/host-key", { host: body.host, port: body.port });
        if (found.hostKey !== accepted) {
          shown.textContent = (accepted ? "The computer at this address now shows a different key. Only go on if you know why, such as a reinstall. " : "") +
            `Its key is ${found.fingerprint}. To check it is the right computer, run ssh-keygen -lf on its host key file. Press Save destination again to accept it.`;
          shown.hidden = false;
          shown.scrollIntoView({ block: "nearest" });
          accepted = found.hostKey;
          return false;
        }
        body.hostKey = accepted;
      }
      await api(x ? "PUT" : "POST", x ? `/backup-destinations/${x.id}` : "/backup-destinations", body);
      load();
    });
    typed().catch((err) => toast(err.message));
    d.showModal();
  }

  async function others(x) {
    const found = await api("GET", `/backup-destinations/${x.id}/backups`);
    const d = $("others-dialog");
    const form = d.querySelector("form");
    const error = d.querySelector(".error");
    error.hidden = true;
    form.elements.confirm.checked = false;
    form.onsubmit = (e) => e.preventDefault();
    const at = path();
    $("others-list").replaceChildren(...(found.length ? found.map((o) =>
      item(`${o.name}, ${when(o.backup.created)}`, [[`Minecraft ${o.backup.version}, ${size(o.backup.sizeMB)}`]], [
        button("Restore here", async () => {
          const q = new URLSearchParams({ destination: x.id, panel: o.panel, server: o.server,
            confirm: form.elements.confirm.checked });
          try {
            await api("POST", `${at}/backups/${o.backup.id}/restore?${q}`);
            d.close();
          } catch (err) {
            error.textContent = err.message;
            error.hidden = false;
          }
        }),
      ])) : [none("There are no backups here that this panel has no record of.")]));
    d.showModal();
  }

  function restore(b) {
    const from = b.places.find((p) => p.id === local) ?? b.places[0];
    const url = `${path()}/backups/${b.id}/restore` + (from.id === local ? "" : `?destination=${from.id}`);
    const undoes = b.reason === "update" ? "This undoes the update. " : "";
    const fetched = from.id === local ? "" : `It is first downloaded from ${from.name}. `;
    confirmAction({
      title: "Restore this backup?",
      body: `${undoes}${fetched}The world and files go back to how they were on ${when(b.created)}, with Minecraft ${b.version}. ` +
        "Anything built or changed since then leaves the server. The current files move to data/trash in CraftWarden's folder.",
      button: "Restore backup", run: () => api("POST", url),
    });
  }

  function remove(b, place) {
    const url = `${path()}/backups/${b.id}` + (place.id === local ? "" : `?destination=${place.id}`);
    let body = `The copy of the backup from ${when(b.created)} on ${place.name} can't be brought back.`;
    if (place.id === local && b.waiting.length) body += ` It has not been sent to ${b.waiting.join(" or ")} yet, and won't be.`;
    confirmAction({
      title: "Delete this backup?", body, button: "Delete backup",
      run: async () => { await api("DELETE", url); load(); },
    });
  }

  $("back-up").onclick = attempt(() => api("POST", `${path()}/backups`));
  $("cancel-restore").onclick = attempt(() => api("DELETE", `${path()}/restore`));
  $("add-plan").onclick = () => editPlan(null);
  $("add-destination").onclick = () => editDestination(null);

  return {
    id: "backups",
    allowed: () => true,
    // Called when the tab is opened.
    open(s) {
      if (s.id !== serverID) {
        backups = [];
        plans = [];
        for (const id of ["plan-list", "backup-list"]) $(id).replaceChildren();
        $("restore-hint").hidden = true;
      }
      drawn = "";
      serverID = s.id;
      this.update(s);
      load();
    },
    // Called whenever the server changes while the tab is showing.
    update(s) {
      if (s.id !== serverID) return this.open(s);
      const finished = busy && !s.job;
      server = s;
      busy = !!s.job;
      $("back-up").hidden = !can("backup");
      $("back-up").disabled = busy || !["running", "stopped", "crashed"].includes(s.state);
      if (finished) load();
      else render();
    },
  };
}
