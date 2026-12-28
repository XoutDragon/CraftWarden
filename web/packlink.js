// Invite players: the link players open to join. Like app.js it uses only the
// API.

export function packTab({ $, el, api, can, toast, confirmAction }) {
  const form = $("panel-invite");
  let shownFor = ""; // the server the form belongs to
  let request = 0;

  const path = (id) => `/servers/${id}/pack-link`;
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);

  function show(link) {
    form.elements.enabled.checked = link.enabled;
    form.elements.address.value = link.address;
    form.elements.notes.value = link.notes;
    status(link);
  }

  // status fills in what follows from the settings, leaving the fields alone.
  function status(link) {
    $("invite-link").hidden = !link.enabled || !link.url;
    const url = location.origin + link.url;
    $("invite-url").href = $("invite-url").textContent = url;
    $("invite-local").hidden = !loopback;
    const problems = link.problems.map((textContent) => el("li", { textContent }));
    if (problems.length) {
      problems.unshift(el("li", {}, el("strong", { textContent: "Players can't download the modpack until this is fixed:" })));
    }
    $("invite-problems").replaceChildren(...problems);
    $("invite-problems").hidden = !problems.length;
    $("invite-warnings").replaceChildren(...link.warnings.map((textContent) => el("li", { textContent })));
    $("invite-warnings").hidden = !link.warnings.length;
  }

  const busy = (on) => { for (const e of form.elements) e.disabled = on; };

  async function open(id) {
    const mine = ++request;
    if (id !== shownFor) {
      shownFor = id;
      form.reset();
      $("invite-link").hidden = $("invite-problems").hidden = $("invite-warnings").hidden = true;
    }
    $("invite-status").textContent = "Checking the mods…";
    busy(true);
    try {
      const link = await api("GET", path(id));
      if (mine !== request) return;
      // Suggest the name the panel was opened under.
      if (!link.url && !loopback) link.address = location.hostname;
      show(link);
      $("invite-status").textContent = "";
      busy(false);
    } catch (err) {
      if (mine === request) $("invite-status").textContent = err.message;
    }
  }

  form.onsubmit = async (e) => {
    e.preventDefault();
    const id = shownFor, mine = ++request;
    const body = {
      enabled: form.elements.enabled.checked,
      address: form.elements.address.value,
      notes: form.elements.notes.value,
    };
    $("invite-status").textContent = "Saving…";
    busy(true);
    try {
      const link = await api("PUT", path(id), body);
      if (mine !== request) return;
      show(link);
      $("invite-status").textContent = "Saved.";
    } catch (err) {
      if (mine !== request) return;
      $("invite-status").textContent = err.message;
    }
    busy(false);
  };

  $("invite-copy").onclick = async () => {
    try {
      await navigator.clipboard.writeText($("invite-url").href);
      toast("Link copied.");
    } catch {
      toast("Couldn't copy it. Select the link and copy it by hand.");
    }
  };

  $("invite-reset").onclick = () => {
    const id = shownFor;
    confirmAction({
      title: "Replace the link?",
      body: "The old link stops working. Send players the new one.",
      button: "Replace",
      run: async () => {
        const link = await api("POST", `${path(id)}/reset`);
        if (id === shownFor) status(link);
      },
    });
  };

  return { id: "invite", allowed: () => can("manage"), open: (s) => open(s.id) };
}
