// The "Bedrock players" switch in Settings. Like app.js it uses only the API.

export function bedrockSwitch({ $, api, toast, current }) {
  let shownFor = ""; // the server the status belongs to
  let status = null;
  let failure = "";
  let sending = false;
  let watching = false; // saw a job, so ask again when it ends
  let request = 0;

  const path = () => `/servers/${shownFor}/geyser`;

  function render() {
    const s = current();
    if (!s || s.id !== shownFor) return;
    if (s.job) watching = true;
    else if (watching) { watching = false; load(shownFor); }

    const box = $("bedrock-switch");
    const stopped = ["stopped", "crashed"].includes(s.state);
    box.checked = !!status?.enabled;
    box.disabled = sending || !!s.job || !stopped || !status?.available;
    $("bedrock-help").textContent = failure || (!status ? "Checking…"
      : !status.available ? status.reason
      : [
        status.enabled ? "To update Geyser, turn this off and on again."
          : "Phones, consoles and Windows Bedrock can join, without a Java account. Adds Geyser and Floodgate.",
        ...status.alsoInstalls.map((name) => `It also adds ${name}, because this server is older than the Minecraft version Geyser speaks.`),
        stopped ? "" : "Stop the server to change this.",
      ].filter(Boolean).join(" "));
    $("bedrock-where").hidden = !status?.enabled;
    if (status?.enabled) {
      $("bedrock-address").textContent = location.hostname;
      $("bedrock-port").textContent = status.port;
      $("bedrock-router").textContent = `Behind a router, forward port ${status.port} for both TCP and UDP. An admin can do that in Settings, under Port forwarding.`;
    }
  }

  async function load(id) {
    if (id !== shownFor) { shownFor = id; status = null; watching = false; }
    failure = "";
    const mine = ++request;
    render();
    try {
      const now = await api("GET", path());
      if (mine !== request) return;
      status = now;
    } catch (err) {
      if (mine !== request) return;
      status = null;
      failure = err.message;
    }
    render();
  }

  $("bedrock-switch").onchange = async () => {
    const id = shownFor, enabled = $("bedrock-switch").checked;
    sending = true;
    render();
    try {
      await api("PUT", path(), { enabled });
      // Setting up can be over before the live view ever shows it, so ask.
      while (id === shownFor && (await api("GET", "/servers")).find((s) => s.id === id)?.job) {
        await new Promise((r) => setTimeout(r, 1000));
      }
    } catch (err) { toast(err.message); }
    sending = false;
    if (id === shownFor) await load(id);
  };

  return { load, render };
}
