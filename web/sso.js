// Single sign-on: the buttons on the sign-in page, linking an account on the
// Account page, and setting providers up on the Accounts page. Like app.js it
// uses only the API.

// What to tell someone who has come back from a provider.
export const ssoNotes = {
  expired: "That took too long, or began in another tab. Try again.",
  failed: "The sign-in did not go through. CraftWarden's log says why.",
  unlinked: "No account here is linked to that sign-in. Sign in with your password, then link it under Account.",
  taken: "It could not be linked. Another account may be linked to that sign-in already.",
  linked: "Linked. You can now use it to sign in.",
};

// How to get a client ID and secret, provider by provider.
const steps = {
  microsoft: [
    "In the Microsoft Entra admin center, open App registrations and choose New registration.",
    "Choose accounts in this organizational directory only.",
    "Under Redirect URI, choose Web and paste the address below.",
    "Copy the Application (client) ID and the Directory (tenant) ID.",
    "Under Certificates & secrets, make a client secret and copy its Value. It expires, so note when.",
  ],
  google: [
    "In the Google Cloud console, open Google Auth Platform and set up the consent screen if asked.",
    "Under Clients, choose Create client, then Web application.",
    "Add the address below as an authorized redirect URI.",
    "Copy the client ID and secret. The secret is shown only once.",
    "While the app is in testing, add each person's address under Audience as a test user.",
  ],
  infomaniak: [
    "In the Infomaniak manager (manager.infomaniak.com), open your profile, then Applications.",
    "Create an application, of the type Application.",
    "Enter the address below as its redirect URL.",
    "Copy the client ID and secret.",
  ],
  other: [
    "At your provider, create a confidential web application that uses the authorization code flow.",
    "Allow the address below as a redirect URI.",
    "Copy its issuer address, client ID and secret. The provider has to accept the secret in the request body.",
  ],
};

export function singleSignOn({ $, el, api, can, toast, confirmAction, onDialogSubmit }) {
  const button = (text, onclick, kind = "") =>
    el("button", { type: "button", className: `btn small ${kind}`, textContent: text, onclick });

  // The sign-in page. A failure to list them leaves the password, which works.
  async function offer(fail) {
    const offers = await api("GET", "/sso").catch(() => []);
    $("sso-buttons").replaceChildren(...offers.map((p) => el("button", {
      type: "button", className: "btn wide", textContent: `Sign in with ${p.name}`,
      onclick: async () => {
        try {
          location.assign((await api("POST", `/sso/start/${p.id}`)).url);
        } catch (err) { fail(err.message); }
      } })));
  }

  // The Account page: which providers this account can sign in with.
  async function account(me) {
    const offers = await api("GET", "/sso").catch(() => []);
    $("sso-account").hidden = !offers.length;
    $("sso-links").replaceChildren(...offers.map((p) => {
      const linked = p.id in me.links;
      const buttons = linked ? [button("Unlink", () => confirmAction({
        title: `Unlink ${p.name}?`, body: "You can still sign in with your password. Other devices are signed out.", button: "Unlink",
        run: async () => { await api("DELETE", `/sso/link/${p.id}`); location.reload(); } }))] : [];
      buttons.push(button(linked ? "Link again" : "Link", () => link(p)));
      return el("li", {}, el("div", { className: "what" }, el("strong", { textContent: p.name }),
        el("small", { textContent: linked ? `Linked as ${me.links[p.id]}` : "Not linked" })), el("div", { className: "row-buttons" }, ...buttons));
    }));
  }

  function link(p) {
    const d = $("sso-link-dialog");
    d.querySelector("form").reset();
    d.querySelector("h2").textContent = `Link ${p.name}`;
    onDialogSubmit(d, async (form) => {
      location.assign((await api("POST", `/sso/link/${p.id}`, { password: form.elements.password.value })).url);
    });
    d.showModal();
  }

  // The Accounts page, for admins.
  async function setup() {
    $("sso-setup").hidden = !can("manage");
    if (!can("manage")) return;
    try {
      const { redirect, providers } = await api("GET", "/sso/settings");
      $("sso-providers").replaceChildren(...providers.map((p) => {
        const what = [el("strong", { textContent: p.title }), el("small", { textContent: p.on ? "On" : "Off" })];
        if (p.on && p.trouble) what.push(el("small", { className: "notice", textContent: p.trouble }));
        const buttons = [button(p.on ? "Edit" : "Set up", () => edit(p, redirect))];
        if (p.on) {
          buttons.push(button("Turn off", () => confirmAction({
            title: `Turn off signing in with ${p.title}?`, body: "Its client ID and secret are removed. Passwords keep working.",
            button: "Turn off", run: async () => { await api("DELETE", `/sso/providers/${p.id}`); setup(); } }), "danger"));
        }
        return el("li", {}, el("div", { className: "what" }, ...what), el("div", { className: "row-buttons" }, ...buttons));
      }));
    } catch (err) { toast(err.message); }
  }

  function edit(p, redirect) {
    const d = $("sso-dialog");
    const form = d.querySelector("form");
    form.reset();
    d.querySelector("h2").textContent = p.title;
    $("sso-trouble").hidden = !p.trouble;
    $("sso-trouble").textContent = p.trouble;
    $("sso-steps").replaceChildren(...steps[p.id].map((textContent) => el("li", { textContent })));
    $("sso-redirect").textContent = redirect;
    for (const [name, shown] of [["name", p.id === "other"], ["issuer", p.id === "other"], ["directory", p.id === "microsoft"]]) {
      const field = form.elements[name];
      field.closest("label").hidden = !shown;
      field.required = shown && name !== "name";
      field.value = shown && p.on ? p[name] : "";
    }
    form.elements.clientId.value = p.clientId;
    form.elements.clientSecret.required = !p.on;
    form.elements.clientSecret.placeholder = p.on ? "Saved. Leave empty to keep it." : "";
    onDialogSubmit(d, async () => {
      await api("PUT", `/sso/providers/${p.id}`, Object.fromEntries(
        ["name", "issuer", "directory", "clientId", "clientSecret"].map((name) => [name, form.elements[name].value])));
      setup();
    });
    d.showModal();
  }

  return { offer, account, setup };
}
