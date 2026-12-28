// The list of launchers that invite pages show, edited in a dialog. Like app.js
// it uses only the API.

export function launcherEditor({ $, el, api, toast, confirmAction }) {
  const dialog = $("launchers-dialog");
  const form = dialog.querySelector("form");
  const rows = $("launcher-rows");
  const error = dialog.querySelector(".error");
  const save = form.querySelector(".buttons button:not([data-close])");
  const fail = (message) => { error.textContent = message; error.hidden = !message; };

  const read = () => [...rows.children].map((row) => ({
    name: row.querySelector("[name=name]").value,
    url: row.querySelector("[name=url]").value,
    steps: row.querySelector("[name=steps]").value,
  }));

  function input(name, value, label, more) {
    return el("input", { name, value, placeholder: label, ariaLabel: label, autocomplete: "off", ...more });
  }

  function row({ name = "", url = "", steps = "" } = {}) {
    const button = (textContent, run) => el("button", { type: "button", className: "btn small", textContent, onclick: run });
    const item = el("li", {},
      input("name", name, "Name", { maxLength: 60, required: true }),
      input("url", url, "Link, starting https://", { maxLength: 300, type: "url" }),
      el("div", { className: "how" }, input("steps", steps, "How it opens a pack", { maxLength: 300 })),
      el("div", { className: "row-buttons" },
        button("Move up", () => item.previousElementSibling?.before(item)),
        button("Move down", () => item.nextElementSibling?.after(item)),
        button("Remove", () => item.remove())));
    return item;
  }

  const show = (list) => rows.replaceChildren(...list.map(row));

  async function open() {
    fail("");
    try {
      show((await api("GET", "/launchers")).launchers);
    } catch (err) {
      toast(err.message);
      return;
    }
    dialog.showModal();
  }

  $("launchers-link").onclick = $("invite-launchers").onclick = open;
  $("launcher-add").onclick = () => {
    const item = row();
    rows.append(item);
    item.querySelector("input").focus();
  };
  $("launcher-usual").onclick = () => confirmAction({
    title: "Go back to the usual list?",
    body: "Your changes to the list of launchers are dropped.",
    button: "Go back",
    run: async () => show((await api("DELETE", "/launchers")).launchers),
  });

  form.onsubmit = async (e) => {
    e.preventDefault();
    save.disabled = true;
    fail("");
    try {
      await api("PUT", "/launchers", { launchers: read() });
      dialog.close();
      toast("Launchers saved.");
    } catch (err) {
      fail(err.message);
    }
    save.disabled = false;
  };
}
