// What the Mods, Plugins and Datapacks tabs share: what is installed on the
// left, and a list to search and add from on the right. Everything from
// Modrinth and CurseForge is written with textContent. Pictures come only from
// Modrinth's own server, which the backend and the page's policy both see to.

// row is one project or file: its picture, name, lines of detail and buttons.
export function row(el, { name, icon, details = [], text = "", off = false, buttons = [] }) {
  const none = "art/pack.svg";
  const img = el("img", { alt: "", loading: "lazy", src: icon || none });
  img.onerror = () => { img.onerror = null; img.src = none; };
  const what = el("div", { className: "what" }, el("strong", { textContent: name }));
  for (const line of details) if (line) what.append(el("small", { textContent: line }));
  if (text) what.append(el("p", { textContent: text }));
  const li = el("li", { className: off ? "off" : "" }, el("span", { className: "picture" }, img), what);
  if (buttons.length) li.append(el("div", { className: "buttons" }, ...buttons));
  return li;
}

export const note = (el, textContent, className = "none") => el("li", { className, textContent });

// jobDone waits for a server's job. A quick one can be over before the live
// view ever shows it, so this asks.
export async function jobDone(api, id, wanted) {
  try {
    while (wanted() && (await api("GET", "/servers")).find((s) => s.id === id)?.job) {
      await new Promise((r) => setTimeout(r, 1000));
    }
  } catch { /* the live view reports a lost connection */ }
}

// sides wires the two buttons that choose a side where only one fits.
export function sides(panel) {
  const buttons = [...panel.querySelectorAll(".side-switch button")];
  const show = (side) => {
    panel.dataset.side = side;
    for (const b of buttons) {
      b.setAttribute("aria-pressed", b.value === side);
      b.classList.toggle("primary", b.value === side);
    }
  };
  for (const b of buttons) b.onclick = () => show(b.value);
  show("installed");
  return show;
}

// browser is the right side. find(query, offset) asks for a page of results and
// draw(hit) makes a row of one.
export function browser({ el, form, input, list, more, find, draw }) {
  let hits = [], query = "", offset = 0, request = 0;

  const redraw = () => { if (hits.length) list.replaceChildren(...hits.map(draw)); };
  async function search(next = false) {
    const mine = ++request;
    const from = next ? offset + 20 : 0;
    more.hidden = true;
    if (!next) {
      hits = [];
      list.replaceChildren(note(el, "Searching…"));
    }
    try {
      const res = await find(query, from);
      if (mine !== request) return;
      offset = from;
      hits.push(...res.hits);
      if (next) list.append(...res.hits.map(draw));
      else if (hits.length) redraw();
      else list.replaceChildren(note(el, "Nothing fits that search."));
      more.hidden = from + res.hits.length >= res.total || !res.hits.length;
    } catch (err) {
      if (mine !== request) return;
      if (!next) return list.replaceChildren(note(el, err.message, "error"));
      list.querySelector(".error")?.remove();
      list.append(note(el, err.message, "error"));
      more.hidden = false; // to try again
    }
  }

  form.onsubmit = (e) => {
    e.preventDefault();
    query = input.value.trim();
    search();
  };
  more.onclick = () => search(true);
  return {
    search: () => search(),
    redraw,
    clear() {
      request++;
      hits = [];
      query = input.value = "";
      list.replaceChildren();
      more.hidden = true;
    },
  };
}
