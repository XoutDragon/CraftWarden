// Suggestions for the console's command line. The server says what can come
// after a space; which of that fits the word being typed is decided here, so a
// request is made once a word and not once a key.

const most = 100; // rows at once

export function commandSuggestions({ $, el, api, serverID }) {
  const input = $("command"), list = $("suggestions"), usage = $("command-usage");
  let known = null; // { key, items, usage }, for what is before the current word
  let request = 0; // goes up when an answer on its way is no longer wanted
  let asking = ""; // the key of that answer
  let fits = [];
  let at = -1; // the row chosen with the arrow keys
  let closed = false; // by the person, until they type again

  // What is before the word at the caret, and that word.
  function parts() {
    const before = input.value.slice(0, input.selectionStart);
    const from = before.lastIndexOf(" ") + 1;
    return { before: before.slice(0, from), word: before.slice(from) };
  }

  function close() {
    request++;
    asking = "";
    fits = [];
    at = -1;
    $("command-help").hidden = true;
    input.setAttribute("aria-expanded", "false");
    input.removeAttribute("aria-activedescendant");
  }

  function choose(i) {
    at = i;
    [...list.children].forEach((row, n) => row.setAttribute("aria-selected", n === i));
    if (i < 0) return input.removeAttribute("aria-activedescendant");
    input.setAttribute("aria-activedescendant", list.children[i].id);
    list.children[i].scrollIntoView({ block: "nearest" });
  }

  function draw() {
    const { before, word } = parts();
    // A slash is not part of the first word.
    const typed = (before.trim() ? word : word.replace(/^\//, "")).toLowerCase();
    const begins = [], holds = [];
    for (const item of known.items) {
      const where = item.toLowerCase().indexOf(typed);
      if (where === 0) begins.push(item);
      else if (where > 0) holds.push(item);
    }
    fits = [...begins, ...holds].slice(0, most);
    // Nothing is left to suggest once the only one is typed out.
    if (fits.length === 1 && fits[0].toLowerCase() === typed) fits = [];
    list.replaceChildren(...fits.map((text, i) => {
      const row = el("li", { id: `suggestion-${i}`, textContent: text, onclick: () => accept(i) });
      row.setAttribute("role", "option");
      row.setAttribute("aria-selected", "false");
      return row;
    }));
    list.hidden = !fits.length;
    list.scrollTop = 0;
    usage.textContent = known.usage;
    usage.hidden = !known.usage;
    at = -1;
    input.removeAttribute("aria-activedescendant");
    input.setAttribute("aria-expanded", String(fits.length > 0));
    $("command-help").hidden = !fits.length && !known.usage;
  }

  async function update() {
    const { before, word } = parts();
    if (closed || input.disabled || !(before + word).trim()) return close();
    const id = serverID(), key = `${id} ${before}`;
    if (known?.key === key) return draw();
    if (asking === key) return;
    close();
    asking = key;
    const mine = request;
    let answer;
    try {
      answer = await api("GET", `/servers/${id}/completions?text=${encodeURIComponent(before)}`);
    } catch {
      answer = { ready: false }; // the console works without
    }
    if (mine !== request) return;
    asking = "";
    if (!answer.ready) return;
    known = { key, items: answer.items, usage: answer.usage };
    draw();
  }

  function accept(i) {
    const { before, word } = parts();
    const slash = !before.trim() && word.startsWith("/") ? "/" : "";
    const rest = input.value.slice(input.selectionStart).replace(/^ /, "");
    const start = `${before}${slash}${fits[i]} `;
    input.value = start + rest;
    input.setSelectionRange(start.length, start.length);
    input.focus();
    update();
  }

  input.addEventListener("input", () => { closed = false; update(); });
  input.addEventListener("blur", close);
  // Pressing a row must not take the focus, which would close the list.
  $("command-help").addEventListener("pointerdown", (e) => e.preventDefault());
  $("command-help").addEventListener("mousedown", (e) => e.preventDefault());

  return {
    // key handles a key while the list is open, and says whether it did.
    key(e) {
      if (e.isComposing || e.ctrlKey || e.altKey || e.metaKey || e.shiftKey) return false;
      if (e.key === "Escape" && !$("command-help").hidden) {
        closed = true;
        close();
      } else if (!fits.length) return false;
      else if (e.key === "ArrowDown") choose((at + 1) % fits.length);
      else if (e.key === "ArrowUp") choose((at <= 0 ? fits.length : at) - 1);
      else if (e.key === "Tab") accept(Math.max(at, 0));
      else if (e.key === "Enter" && at >= 0) accept(at);
      else return false;
      e.preventDefault();
      return true;
    },
    close,
    // forget is for when a server has started anew, perhaps with other commands.
    forget() { known = null; close(); },
  };
}
