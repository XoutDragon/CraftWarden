// The Audit log page: who did what, and when, newest first. Admins see it, and
// the accounts an admin allows. Like app.js it uses only the API.

// What each change is called. One that is not here is shown as it is recorded.
const names = {
  "POST /api/setup": "created the first account", "POST /api/login": "signed in", "POST /api/logout": "signed out",
  "POST /api/login/code": "signed in with a code", "failed sign-in code": "gave a wrong sign-in code",
  "POST /api/two-step": "started setting up two-step sign-in", "POST /api/two-step/confirm": "turned two-step sign-in on",
  "DELETE /api/two-step": "turned two-step sign-in off",
  "PUT /api/sso/providers/{id}": "set up single sign-on", "DELETE /api/sso/providers/{id}": "turned off a single sign-on provider",
  "DELETE /api/sso/link/{id}": "unlinked single sign-on",
  "failed sign-in": "failed to sign in", "reset-password": "reset a password", "POST /api/password": "changed their password",
  "POST /api/users": "added an account", "PATCH /api/users/{name}": "changed an account", "DELETE /api/users/{name}": "deleted an account",
  "POST /api/roles": "added a role", "PUT /api/roles/{role}": "changed a role", "DELETE /api/roles/{role}": "deleted a role",
  "PUT /api/roles/{role}/members/{name}": "added a role member", "DELETE /api/roles/{role}/members/{name}": "removed a role member",
  "POST /api/tokens": "made an agent token", "DELETE /api/tokens/{token}": "revoked an agent token",
  "PATCH /api/branding": "renamed the panel", "PUT /api/branding/logo": "changed the logo", "DELETE /api/branding/logo": "removed the logo",
  "PUT /api/branding/background": "changed the sign-in picture", "DELETE /api/branding/background": "removed the sign-in picture",
  "PUT /api/launchers": "changed the launcher list", "DELETE /api/launchers": "reset the launcher list",
  "PUT /api/curseforge": "set the CurseForge key", "DELETE /api/curseforge": "removed the CurseForge key",
  "POST /api/port-forwarding/open": "opened ports on the router", "POST /api/port-forwarding/close": "closed ports on the router",
  "POST /api/servers": "created a server",
  "POST /api/server-imports": "uploaded a server to import", "POST /api/server-imports/copy": "copied a server to import",
  "POST /api/server-imports/all": "started importing servers", "DELETE /api/server-imports": "stopped an import",
  "imported a server": "imported a server", "PATCH /api/servers/{id}": "changed a server", "DELETE /api/servers/{id}": "deleted a server",
  "POST /api/servers/{id}/start": "started the server", "POST /api/servers/{id}/stop": "stopped the server",
  "POST /api/servers/{id}/restart": "restarted the server", "POST /api/servers/{id}/kill": "force stopped the server",
  "POST /api/servers/{id}/install": "set the server up again", "POST /api/servers/{id}/eula": "accepted the EULA",
  "POST /api/servers/{id}/command": "sent a command", "POST /api/servers/{id}/players": "changed a player",
  "PATCH /api/servers/{id}/properties": "changed settings", "PUT /api/servers/{id}/jvm-args": "changed JVM arguments",
  "PUT /api/servers/{id}/icon": "changed the picture", "DELETE /api/servers/{id}/icon": "removed the picture",
  "PUT /api/servers/{id}/crash-restart": "changed restarting after a crash",
  "POST /api/servers/{id}/schedules": "added a schedule", "PUT /api/servers/{id}/schedules/{schedule}": "changed a schedule",
  "DELETE /api/servers/{id}/schedules/{schedule}": "deleted a schedule",
  "POST /api/servers/{id}/backups": "started a backup", "DELETE /api/servers/{id}/backups/{backup}": "deleted a backup",
  "POST /api/servers/{id}/backups/{backup}/restore": "restored a backup", "DELETE /api/servers/{id}/restore": "cancelled a restore",
  "GET /api/servers/{id}/backups/{backup}/file": "downloaded a backup",
  "POST /api/servers/{id}/backup-plans": "added a backup plan", "PUT /api/servers/{id}/backup-plans/{plan}": "changed a backup plan",
  "DELETE /api/servers/{id}/backup-plans/{plan}": "deleted a backup plan", "POST /api/servers/{id}/backup-plans/{plan}/run": "ran a backup plan",
  "PUT /api/servers/{id}/backup-schedule": "changed the backup schedule",
  "POST /api/backup-destinations": "added a backup destination", "PUT /api/backup-destinations/{destination}": "changed a backup destination",
  "DELETE /api/backup-destinations/{destination}": "removed a backup destination",
  "GET /api/servers/{id}/files/text": "opened a file", "GET /api/servers/{id}/files/download": "downloaded a file",
  "PUT /api/servers/{id}/files/text": "saved a file", "POST /api/servers/{id}/files/upload": "uploaded a file",
  "POST /api/servers/{id}/files/folder": "made a folder", "PATCH /api/servers/{id}/files": "renamed or moved a file",
  "DELETE /api/servers/{id}/files": "deleted a file",
  "POST /api/servers/{id}/content": "added mods or plugins", "POST /api/servers/{id}/content/upload": "uploaded a mod or plugin",
  "PATCH /api/servers/{id}/content/{file}": "turned a mod or plugin on or off", "DELETE /api/servers/{id}/content/{file}": "removed a mod or plugin",
  "POST /api/servers/{id}/datapacks": "added a datapack", "POST /api/servers/{id}/datapacks/upload": "uploaded a datapack",
  "PATCH /api/servers/{id}/datapacks/{name}": "turned a datapack on or off", "DELETE /api/servers/{id}/datapacks/{name}": "removed a datapack",
  "POST /api/servers/{id}/updates": "updated the server", "PUT /api/servers/{id}/pack-link": "changed the invite page",
  "POST /api/servers/{id}/pack-link/reset": "made a new invite link", "PUT /api/servers/{id}/geyser": "changed Bedrock players",
  "POST /api/networks": "created a network", "PATCH /api/networks/{id}": "changed a network", "DELETE /api/networks/{id}": "deleted a network",
  "POST /api/networks/{id}/start": "started the network", "POST /api/networks/{id}/stop": "stopped the network",
  "POST /api/networks/{id}/restart": "restarted the network", "POST /api/networks/{id}/worlds": "added a world to a network",
  "DELETE /api/networks/{id}/worlds/{server}": "took a world out of a network", "POST /api/plugins": "installed an extension",
  "scheduled restart": "restarted the server as scheduled", "scheduled command": "sent a scheduled command",
  "scheduled backup": "started a scheduled backup", "restart after a crash": "started the server again after a crash",
};
const kinds = { token: " (AI agent)", plugin: " (extension)" };

export function auditPage({ $, el, api, toast, servers, networks }) {
  let oldest = "";
  let request = 0; // so a slow answer to an earlier filter can't win
  let timer = 0;

  function row(e) {
    const where = servers().find((s) => s.id === e.server)?.name ?? networks(e.server) ?? e.server;
    const name = names[e.action] ?? (e.action.startsWith("mcp ") ? `used ${e.action.slice(4)}` : e.action);
    return el("li", {}, el("div", { className: "what" },
      el("span", {}, el("strong", { textContent: (e.user || "Someone") + (kinds[e.kind] ?? "") }), ` ${name}`),
      e.detail ? el("small", { textContent: e.detail }) : "",
      el("small", { textContent: [new Date(e.time).toLocaleString(), where, e.address].filter(Boolean).join(" · ") })));
  }

  async function load(older = false) {
    const mine = ++request;
    const form = $("audit-filter").elements;
    const query = new URLSearchParams({ q: form.q.value.trim(), user: form.user.value.trim(), server: form.server.value });
    if (older) query.set("before", oldest);
    try {
      const got = await api("GET", `/audit?${query}`);
      if (mine !== request) return;
      const rows = got.entries.map(row);
      if (older) $("audit-list").append(...rows);
      else $("audit-list").replaceChildren(...(rows.length ? rows : [el("li", { className: "none", textContent: "Nothing to show." })]));
      oldest = got.entries.at(-1)?.time ?? oldest;
      $("audit-older").hidden = !got.more;
    } catch (err) { if (mine === request) toast(err.message); }
  }

  function open() {
    const select = $("audit-filter").elements.server;
    const chosen = select.value;
    select.replaceChildren(el("option", { value: "", textContent: "All servers" }),
      ...servers().map((s) => el("option", { value: s.id, textContent: s.name, selected: s.id === chosen })));
    load();
  }

  $("audit-filter").oninput = () => { clearTimeout(timer); timer = setTimeout(load, 300); };
  $("audit-filter").onsubmit = (e) => { e.preventDefault(); load(); };
  $("audit-older").onclick = () => load(true);
  $("audit-refresh").onclick = () => load();

  return { load: open };
}
