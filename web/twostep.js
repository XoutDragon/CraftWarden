// Two-step sign-in on the Account page: turning it on with an authenticator
// app, and off again. Like app.js it uses only the API.

export function twoStepSettings({ $, el, api, toast, onDialogSubmit }) {
  let me = null;

  function show(account) {
    me = account;
    $("two-step-state").textContent = me.twoStep
      ? "Two-step sign-in is on: signing in takes your password and a code from your authenticator app."
      : "Two-step sign-in is off. Turn it on to ask for a code from your phone as well as your password.";
    $("two-step-on").hidden = me.twoStep;
    $("two-step-off").hidden = !me.twoStep;
    const needs = me.twoStep ? [] : me.needsTwoStep;
    $("two-step-needed").hidden = !needs.length;
    $("two-step-needed").textContent = `${needs.join(", ")}: ${needs.length === 1 ? "this role gives" : "these roles give"} you nothing until you turn two-step sign-in on.`;
  }

  // The QR code, drawn here from its squares.
  function draw(rows) {
    const canvas = $("two-step-qr"), size = 4, margin = 4;
    canvas.width = canvas.height = (rows.length + 2 * margin) * size;
    const g = canvas.getContext("2d");
    g.fillStyle = "#fff";
    g.fillRect(0, 0, canvas.width, canvas.height);
    g.fillStyle = "#000";
    rows.forEach((row, y) => [...row].forEach((square, x) => {
      if (square === "1") g.fillRect((x + margin) * size, (y + margin) * size, size, size);
    }));
  }

  function scan(started) {
    const d = $("two-step-scan");
    d.querySelector("form").reset();
    draw(started.qr);
    $("two-step-secret").textContent = started.secret.match(/.{1,4}/g).join(" ");
    $("two-step-link").href = started.uri;
    onDialogSubmit(d, async (form) => {
      const { recovery } = await api("POST", "/two-step/confirm", { code: form.elements.code.value });
      $("recovery-codes").textContent = recovery.join("\n");
      $("recovery-dialog").showModal();
    });
    d.showModal();
  }

  $("two-step-on").onclick = () => {
    const d = $("two-step-start");
    d.querySelector("form").reset();
    onDialogSubmit(d, async (form) => {
      scan(await api("POST", "/two-step", { password: form.elements.password.value }));
    });
    d.showModal();
  };

  $("two-step-off").onclick = () => {
    const d = $("two-step-stop");
    d.querySelector("form").reset();
    onDialogSubmit(d, async (form) => {
      await api("DELETE", "/two-step", { password: form.elements.password.value, code: form.elements.code.value });
      toast("Two-step sign-in is off.");
      location.reload();
    });
    d.showModal();
  };

  // The roles that asked for it count now, so the page is loaded anew.
  $("recovery-dialog").onclose = () => location.reload();
  $("recovery-dialog").oncancel = (e) => e.preventDefault(); // Escape must not lose the codes
  $("recovery-dialog").querySelector("form").onsubmit = (e) => { e.preventDefault(); $("recovery-dialog").close(); };

  return { show };
}
