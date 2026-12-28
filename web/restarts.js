// The Restarts tab: starting again after a crash, and what happens by the clock.

const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const week = [1, 2, 3, 4, 5, 6, 0]; // as shown
const intervals = [[5, "Every 5 minutes"], [10, "Every 10 minutes"], [15, "Every 15 minutes"], [30, "Every 30 minutes"],
  [60, "Every hour"], [120, "Every 2 hours"], [180, "Every 3 hours"], [240, "Every 4 hours"], [360, "Every 6 hours"],
  [480, "Every 8 hours"], [720, "Every 12 hours"]];

export function restartsTab({ $, el, api, can, toast, confirmAction, attempt, onDialogSubmit }) {
  let serverID = "";
  let list = [];
  let request = 0; // so a slow answer for another server can't win
  let timer = 0;
  let state = "";

  const path = (id = serverID) => `/servers/${id}`;
  const when = (t) => new Date(t).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" });
  const often = (minutes) => intervals.find(([m]) => m === minutes)?.[1] ?? `Every ${minutes} minutes`;
  const on = (c) => {
    if (!c.days?.length) return c.everyMinutes ? "" : "Every day";
    const which = c.days.join() === "1,2,3,4,5" ? "Monday to Friday" : c.days.join() === "0,6" ? "Saturday and Sunday"
      : week.filter((d) => c.days.includes(d)).map((d) => days[d]).join(", ");
    return c.everyMinutes ? `, ${which}` : which;
  };
  const timing = (c) => (c.everyMinutes ? often(c.everyMinutes) + on(c) : `${on(c)} at ${c.time}`);

  async function load() {
    const mine = ++request;
    clearTimeout(timer);
    try {
      const got = await api("GET", `${path()}/schedules`);
      if (mine !== request) return;
      list = got.schedules;
      $("schedule-clock").textContent = `Times are by the clock of the computer CraftWarden runs on, where it is ${got.now}.`;
      render();
      if (!$("panel-restarts").hidden) timer = setTimeout(load, 30000);
    } catch (err) {
      if (mine === request) toast(err.message);
    }
  }

  function render() {
    const button = (text, onclick, danger = "") =>
      el("button", { type: "button", className: `btn small ${danger}`, textContent: text, onclick });
    $("schedule-list").replaceChildren(...(list.length ? list.map((c) => {
      const lines = [[c.warn ? `${timing(c)}, with a warning in chat` : timing(c)]];
      if (c.waiting) lines.push(["Waiting for the server to finish what it is doing."]);
      else lines.push([c.enabled ? `Next ${when(c.next)}` : "Off"]);
      if (c.problem) lines.push([`Skipped ${when(c.last)}: ${c.problem}.`, "problem"]);
      const title = c.action === "restart" ? "Restart" : c.command || "A command";
      return el("li", {}, el("div", {}, el("strong", { textContent: title }),
        ...lines.map(([textContent, className = ""]) => el("small", { textContent, className }))),
      c.action === "restart" || can("command") ? button("Edit", () => edit(c)) : "",
      button("Delete", () => {
        const url = `${path()}/schedules/${c.id}`;
        confirmAction({ title: "Delete this schedule?", body: `${title}: ${timing(c)}.`, button: "Delete schedule",
          run: async () => { await api("DELETE", url); load(); } });
      }, "danger"));
    }) : [el("li", { className: "none", textContent: "Nothing is scheduled." })]));
  }

  function edit(c) {
    const d = $("schedule-dialog");
    const f = d.querySelector("form").elements;
    d.querySelector("h2").textContent = c ? "Change schedule" : "Add to schedule";
    // Sending commands needs that permission too.
    for (const o of f.action.options) o.disabled = o.value !== "restart" && !can("command");
    f.action.value = c?.action ?? "restart";
    f.command.value = c?.command ?? "";
    f.time.value = c?.time || "04:00";
    f.warn.checked = c?.warn ?? true;
    f.enabled.checked = c?.enabled ?? true;
    const chosen = c?.days?.length ? c.days : week;
    $("schedule-days").replaceChildren(...week.map((day) => el("label", { title: days[day] },
      el("input", { type: "checkbox", name: "day", value: day, checked: chosen.includes(day), ariaLabel: days[day] }),
      el("span", { textContent: days[day].slice(0, 3) }))));
    let every = c?.everyMinutes ?? 0;
    const show = () => {
      const restart = f.action.value === "restart";
      // A restart takes a while, so it comes once an hour at most.
      const offered = intervals.filter(([m]) => !restart || m >= 60);
      if (every && !offered.some(([m]) => m === every)) {
        if (restart) every = 60;
        else offered.push([every, often(every)]);
      }
      f.every.replaceChildren(...[[0, "At a time of day"], ...offered].map(([m, textContent]) =>
        el("option", { value: m, textContent, selected: m === every })));
      d.querySelector("[data-command]").hidden = restart;
      f.command.required = !restart;
      d.querySelector("[data-warn]").hidden = !restart;
      d.querySelector("[data-time]").hidden = every > 0;
      f.time.required = !every;
    };
    f.action.onchange = show;
    f.every.onchange = () => { every = Number(f.every.value); show(); };
    show();
    const at = path();
    onDialogSubmit(d, async () => {
      const picked = [...d.querySelectorAll("[name=day]:checked")].map((x) => Number(x.value));
      if (!picked.length) throw new Error("Choose at least one day.");
      const restart = f.action.value === "restart";
      await api(c ? "PUT" : "POST", `${at}/schedules${c ? `/${c.id}` : ""}`, {
        action: f.action.value, command: restart ? "" : f.command.value, time: every ? "" : f.time.value,
        everyMinutes: every, days: picked, warn: restart && f.warn.checked, enabled: f.enabled.checked,
      });
      load();
    });
    d.showModal();
  }

  $("add-schedule").onclick = () => edit(null);
  $("crash-restart").onchange = attempt(async () => {
    const box = $("crash-restart"), enabled = box.checked;
    try {
      await api("PUT", `${path()}/crash-restart`, { enabled });
    } catch (err) {
      box.checked = !enabled;
      throw err;
    }
  });

  return {
    id: "restarts",
    allowed: () => can("schedule"),
    open(s) {
      if (s.id !== serverID) $("schedule-list").replaceChildren();
      serverID = s.id;
      state = s.state;
      $("crash-restart").checked = s.crashRestart;
      load();
    },
    update(s) {
      if (s.id !== serverID) return this.open(s);
      $("crash-restart").checked = s.crashRestart;
      if (s.state !== state) load();
      state = s.state;
    },
  };
}
