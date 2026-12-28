// The Accounts page: who can sign in, and the custom roles that give some of
// them more on chosen servers. Admins see all of it; whoever manages a role sees
// that role, to choose who is in it. Like app.js it uses only the API.

// What a custom role can allow on a server, in the order shown.
const columns = [["access", "Access"], ["power", "Start and stop"], ["console", "Console"], ["logs", "Logs"],
  ["players", "Players"], ["backups", "Backups"], ["schedule", "Schedule"], ["mods", "Mods and plugins"],
  ["files", "Files"], ["settings", "Settings"]];
const accountRoles = [["none", "Only custom roles"], ["viewer", "Viewer"], ["operator", "Operator"], ["admin", "Admin"]];

export function accountsPage({ $, el, api, can, toast, confirmAction, onDialogSubmit, me, servers, sso }) {
  let roles = [];
  let accounts = []; // names

  async function load() {
    try {
      sso.setup();
      const admin = can("manage");
      const [users, view] = await Promise.all([admin ? api("GET", "/users") : [], api("GET", "/roles")]);
      ({ roles, accounts } = view);
      for (const id of ["new-user", "account-list", "new-role"]) $(id).hidden = !admin;
      $("user-list").replaceChildren(...users.map(userRow));
      $("role-list").replaceChildren(...(roles.length ? roles.map(roleRow)
        : [el("li", { className: "none", textContent: "No custom roles yet." })]));
    } catch (err) { toast(err.message); }
  }

  // --- Accounts ---

  function userRow(user) {
    const mine = user.name === me().name;
    const path = `/users/${encodeURIComponent(user.name)}`;
    const role = el("select", { ariaLabel: `Role of ${user.name}` }, ...accountRoles.map(
      ([value, textContent]) => el("option", { value, textContent, selected: value === user.role })));
    role.onchange = async () => {
      if (mine) {
        const next = role.value;
        role.value = user.role;
        confirmAction({
          title: "Change your own role?", body: "You will be signed out, and may not be able to change it back.",
          button: "Change role", run: () => api("PATCH", path, { role: next }) });
        return;
      }
      try { await api("PATCH", path, { role: role.value }); } catch (err) { toast(err.message); }
      load();
    };
    const buttons = mine ? [] : [
      el("button", { type: "button", className: "btn small", textContent: "Reset password", onclick: () => {
        const d = $("reset-dialog");
        d.querySelector("form").reset();
        d.querySelector("h2").textContent = `New password for ${user.name}`;
        onDialogSubmit(d, async (form) => {
          await api("PATCH", path, { password: form.elements.password.value });
          toast("Password set.");
        });
        d.showModal();
      } }),
      el("button", { type: "button", className: "btn small danger", textContent: "Delete", onclick: () => confirmAction({
        title: `Delete ${user.name}?`, body: "They are signed out and can no longer sign in.",
        button: "Delete account", run: async () => { await api("DELETE", path); load(); } }) }),
    ];
    const reads = el("input", { type: "checkbox", checked: user.audit, onchange: async () => {
      try { await api("PATCH", path, { audit: reads.checked }); } catch (err) { toast(err.message); }
      load();
    } });
    // Admins may read it anyway.
    const log = user.role === "admin" ? "" : el("label", { className: "may-audit" }, reads, "Reads the audit log");
    // For someone who has lost their phone and their recovery codes.
    if (user.twoStep && !mine) {
      buttons.push(button("Turn off two-step", () => confirmAction({
        title: `Turn off two-step sign-in for ${user.name}?`,
        body: "Their password is then enough to sign in, until they turn it on again.",
        button: "Turn off", run: async () => { await api("PATCH", path, { twoStep: false }); load(); } })));
    }
    if (user.links && !mine) {
      buttons.push(button("Unlink sign-on", () => confirmAction({
        title: `Unlink single sign-on from ${user.name}?`,
        body: "Only their password signs them in, until they link it again.",
        button: "Unlink", run: async () => { await api("PATCH", path, { unlink: true }); load(); } })));
    }
    const name = el("strong", { textContent: mine ? `${user.name} (you)` : user.name });
    if (user.twoStep) name.append(el("small", { textContent: " · two-step" }));
    return el("li", {}, name, log, role, ...buttons);
  }

  // --- Custom roles ---

  const button = (text, onclick, kind = "") =>
    el("button", { type: "button", className: `btn small ${kind}`, textContent: text, onclick });

  function roleRow(r) {
    const count = Object.keys(r.servers).length;
    const lines = [
      `${count === 1 ? "1 server" : `${count} servers`}${r.manager ? `, managed by ${r.manager}` : ""}${r.twoStep ? ", needs two-step sign-in" : ""}`,
      r.members.length ? `Members: ${r.members.join(", ")}` : "No members",
    ];
    return el("li", {}, el("div", { className: "what" }, el("strong", { textContent: r.name }),
      ...lines.map((textContent) => el("small", { textContent }))),
    el("div", { className: "row-buttons" }, button("Members", () => chooseMembers(r)),
      ...(can("manage") ? [button("Edit", () => editRole(r)),
        button("Delete", () => confirmAction({
          title: `Delete the role ${r.name}?`, body: "Its members lose what it gave them. Their accounts stay.",
          button: "Delete role", run: async () => { await api("DELETE", `/roles/${r.id}`); load(); } }), "danger")] : [])));
  }

  function chooseMembers(r) {
    const d = $("members-dialog");
    d.querySelector("h2").textContent = `Members of ${r.name}`;
    const has = new Set(r.members);
    $("member-choices").replaceChildren(...accounts.map((name) => el("label", { className: "check" },
      el("input", { type: "checkbox", value: name, checked: has.has(name) }), el("span", { textContent: name }))));
    onDialogSubmit(d, async () => {
      try {
        for (const box of $("member-choices").querySelectorAll("input")) {
          if (box.checked === has.has(box.value)) continue;
          await api(box.checked ? "PUT" : "DELETE", `/roles/${r.id}/members/${encodeURIComponent(box.value)}`);
        }
      } finally { load(); } // some may have been changed before one failed
    });
    d.showModal();
  }

  // The permissions on one server. Any of them includes seeing the server.
  function serverChoices(s, chosen) {
    const boxes = columns.map(([value, label]) => el("input", { type: "checkbox", value, checked: chosen.includes(value) }));
    const [access, ...rest] = boxes;
    access.onchange = () => { if (!access.checked) rest.forEach((b) => { b.checked = false; }); };
    for (const box of rest) box.onchange = () => { if (box.checked) access.checked = true; };
    const set = el("fieldset", {}, el("legend", { textContent: s.name }),
      ...columns.map(([, label], i) => el("label", { className: "check" }, boxes[i], el("span", { textContent: label }))));
    set.dataset.server = s.id;
    return set;
  }

  function editRole(r) {
    const d = $("role-dialog");
    const f = d.querySelector("form").elements;
    d.querySelector("h2").textContent = r ? "Change role" : "New role";
    f.name.value = r?.name ?? "";
    f.twoStep.checked = !!r?.twoStep;
    f.manager.replaceChildren(...["", ...accounts].map((name) =>
      el("option", { value: name, textContent: name || "No manager", selected: name === (r?.manager ?? "") })));
    const all = servers();
    $("role-servers").replaceChildren(...(all.length ? all.map((s) => serverChoices(s, r?.servers[s.id] ?? []))
      : [el("p", { className: "hint", textContent: "There are no servers yet." })]));
    onDialogSubmit(d, async () => {
      const chosen = {};
      for (const set of $("role-servers").querySelectorAll("fieldset")) {
        const on = [...set.querySelectorAll("input:checked")].map((x) => x.value);
        if (on.length) chosen[set.dataset.server] = on;
      }
      await api(r ? "PUT" : "POST", r ? `/roles/${r.id}` : "/roles",
        { name: f.name.value, manager: f.manager.value, servers: chosen, twoStep: f.twoStep.checked });
      load();
    });
    d.showModal();
  }

  $("new-role").onclick = () => editRole(null);

  return { load };
}
