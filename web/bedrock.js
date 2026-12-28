// The Update button of a Bedrock server. Players' games update by themselves
// and can't join an older server.

export function bedrockUpdater({ $, api, confirmAction, attempt, current }) {
  const found = new Map(); // server id → {current, latest, newer}
  const asked = new Set();

  $("update").onclick = () => {
    const s = current();
    const u = found.get(s.id);
    confirmAction({
      title: `Update to Bedrock ${u.latest}?`,
      body: "The server is backed up first. Worlds, settings, the allowlist and permissions stay. Other files you changed in the program's own folders are replaced; the old ones move to data/trash.",
      button: "Update", run: () => api("POST", `/servers/${s.id}/bedrock-update`) });
  };

  async function check(id) {
    try {
      found.set(id, await api("GET", `/servers/${id}/bedrock-update`));
      render(current());
    } catch { /* Mojang's list is unreachable; ask again next time */
      asked.delete(id);
    }
  }

  function render(s) {
    let u = s && found.get(s.id);
    // Ask again once the server's version has changed.
    if (u && u.current !== s.version) {
      found.delete(s.id);
      asked.delete(s.id);
      u = undefined;
    }
    if (s?.kind === "bedrock" && !asked.has(s.id)) {
      asked.add(s.id);
      attempt(() => check(s.id))();
    }
    $("update").hidden = !u?.newer || !["stopped", "crashed"].includes(s.state) || !!s.job;
  }

  return { render };
}
