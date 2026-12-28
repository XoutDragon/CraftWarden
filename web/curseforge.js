// The CurseForge key, and the switch between Modrinth and CurseForge that
// appears once there is one. The key is only ever sent, never read back.

export function curseForge({ $, api, toast }) {
  let keySet = false;
  const listeners = [];
  const tell = () => { for (const fn of listeners) fn(keySet); };

  async function refresh() {
    try {
      ({ keySet } = await api("GET", "/curseforge"));
    } catch { return; } // the switch stays as it was
    tell();
  }

  const d = $("curse-dialog");
  const form = d.querySelector("form");
  const error = d.querySelector(".error");
  const fail = (message) => { error.textContent = message; error.hidden = !message; };
  const save = form.querySelector(".buttons button:not([data-close])");

  async function change(method, body, done) {
    save.disabled = $("curse-remove").disabled = true;
    fail("");
    try {
      ({ keySet } = await api(method, "/curseforge", body));
      form.reset();
      d.close();
      tell();
      toast(done);
    } catch (err) {
      fail(err.message);
    }
    save.disabled = $("curse-remove").disabled = false;
  }

  form.onsubmit = (e) => {
    e.preventDefault();
    change("PUT", { key: form.elements.key.value }, "CurseForge added.");
  };
  $("curse-remove").onclick = () => change("DELETE", undefined, "CurseForge key removed.");
  $("curse-link").onclick = () => {
    form.reset();
    fail("");
    $("curse-state").textContent = keySet ? "A key is saved. It can't be shown; enter a new one to replace it." : "";
    $("curse-state").hidden = $("curse-remove").hidden = !keySet;
    d.showModal();
  };

  return {
    refresh,
    // onChange is told whether there is a key, now and whenever that changes.
    onChange(fn) { listeners.push(fn); fn(keySet); },
  };
}
