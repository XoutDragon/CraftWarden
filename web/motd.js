// The message under a server's name in Minecraft's server list: a drawing of
// the list, and the editor. motdtext.js knows the codes.
import { abilities, blend, clear, colorOf, hasStyle, layout, linesOf, padded, read, setColor, setStyle, styles,
  typed, unpadded, write } from "./motdtext.js";

export { abilities };

// Colors to go through, and the nearest of Minecraft's 16 for servers that
// have no others.
const blends = [
  ["Sunset", ["#ff5f6d", "#ffc371"], ["d", "c", "6"]],
  ["Fire", ["#ff3c00", "#ffb300", "#fff06a"], ["c", "6", "e"]],
  ["Forest", ["#b8f06a", "#2fa84f"], ["a", "2"]],
  ["Ocean", ["#5ce1ff", "#2f7bff"], ["b", "3", "9"]],
  ["Amethyst", ["#e3a6ff", "#8a4dff"], ["d", "5"]],
  ["Ice", ["#ffffff", "#8fd8ff"], ["f", "b"]],
  ["Rainbow", ["#ff5555", "#ffaa00", "#ffff55", "#55ff55", "#55ffff", "#b47aff"], ["c", "6", "e", "a", "b", "d"]],
];
const symbols = [..."★☆❤⚔⛏☠☀☂⚑♫⚡❄⌂→←»«•│▶◀◆●✔✘"];

// Messages to start from. Each line is parts of [text, color or blend, styles].
const ideas = (name) => [
  { center: true, lines: [[[`★ ${name} ★`, "Sunset", "l"]], [["Everyone is welcome", "7"]]] },
  { center: true, lines: [[["» ", "8"], [name, "Ocean", "l"], [" «", "8"]], [["Survival with friends", "f"]]] },
  { lines: [[[name, "a", "l"], [" │ ", "8"], ["Survival", "f"]], [["Build, explore and stay alive", "7"]]] },
  { lines: [[[name, "Amethyst", "l"]], [["NEW ", "e", "l"], ["A fresh world just opened", "f"]]] },
  { center: true, lines: [[[name, "Rainbow", "l"]], [["Come and play!", "f"]]] },
  { lines: [[[name, "f"]], [["⚑ ", "c"], ["Friends only. Ask for an invite.", "7"]]] },
];

const still = matchMedia("(prefers-reduced-motion: reduce)");
const letters = "abcdeghjmnopqrsuvwxyzABCDEFGHJKLMNOPQRSTUVWXYZ0123456789"; // all as wide as each other

export function motdEditor({ $, el, toast, onDialogSubmit }) {
  // --- Drawing ---

  const pen = document.createElement("canvas").getContext("2d");
  const font = getComputedStyle(document.documentElement).getPropertyValue("--pixel-font");
  const widths = new Map();
  // One pixel of the game is one of the 9 the letters are drawn on.
  function width(text, i, look) {
    if (/[\udc00-\udfff]/.test(text[i])) return 0; // counted with its first half
    const c = String.fromCodePoint(text.codePointAt(i));
    if (!widths.has(c)) {
      pen.font = `9px ${font}`;
      widths.set(c, Math.round(pen.measureText(c).width));
    }
    return widths.get(c) + (look.style & styles.l ? 1 : 0);
  }
  const fonts = Promise.all(["CraftWarden Text", "CraftWarden Text Extra", "CraftWarden Text Cyrillic"]
    .map((name) => document.fonts.load(`9px "${name}"`, "a★я"))).then(() => widths.clear()).catch(() => {});

  function run(text, look, picked) {
    const color = colorOf(look.color);
    const has = (code) => look.style & styles[code];
    const span = el("span", { textContent: text });
    span.style.setProperty("--c", color);
    if (has("l")) span.classList.add("bold");
    if (has("o")) span.classList.add("slanted");
    const line = [has("n") && "underline", has("m") && "line-through"].filter(Boolean).join(" ");
    if (line) span.style.textDecorationLine = line;
    if (has("k")) span.dataset.scrambled = text;
    if (picked) span.classList.add("picked");
    return span;
  }

  // rows draws parts of a message, each as a line, with what is selected marked.
  function rows(message, parts, picked = [0, 0]) {
    return parts.map(([start, end]) => {
      const row = el("div", { className: "motd-line" });
      for (let i = start, from = start; i < end; i++) {
        const on = (n) => n >= picked[0] && n < picked[1];
        const a = message.looks[i], b = message.looks[i + 1];
        if (i + 1 < end && a.color === b.color && a.style === b.style && on(i) === on(i + 1)) continue;
        row.append(run(message.text.slice(from, i + 1), a, on(i)));
        from = i + 1;
      }
      return row;
    });
  }
  // lines draws it as the game does.
  const lines = (message) => rows(message, layout(message, width).slice(0, 2));

  setInterval(() => {
    if (still.matches || document.hidden) return;
    for (const span of document.querySelectorAll("[data-scrambled]")) {
      span.textContent = span.dataset.scrambled.replace(/[^\s]/g, () => letters[Math.floor(Math.random() * letters.length)]);
    }
  }, 80);

  // entry draws a server as the list has it: {name, icon, most}, icon being
  // the address of a picture, or "".
  function entry(box, server, message) {
    if (!box.firstChild) {
      box.append(el("div", { className: "listing-icon" }), el("div", { className: "listing-name" }),
        el("div", { className: "listing-count" }), el("i", { className: "listing-ping" }), el("div", { className: "listing-text" }));
    }
    const [icon, name, count, , text] = box.children;
    if (icon.dataset.shows !== server.icon) {
      icon.dataset.shows = server.icon;
      const img = el("img", { src: server.icon, alt: "" });
      img.onerror = () => img.remove(); // one a mod left damaged
      icon.replaceChildren(...(server.icon ? [img] : []));
    }
    name.textContent = server.name;
    count.textContent = `0/${server.most}`;
    text.replaceChildren(...lines(message));
  }

  const show = (code, can) => padded(unpadded(read(code, can), width), width);

  // preview draws a server's saved message on its page.
  async function preview(box, server) {
    await fonts;
    const key = JSON.stringify([server.name, server.icon, server.most, server.code, server.can.styles]);
    if (box.dataset.shows === key) return;
    box.dataset.shows = key;
    const message = show(server.code, server.can);
    entry(box, server, message);
    box.setAttribute("aria-label", `${server.name} in Minecraft's server list: ${message.text.trim()}`);
  }

  // --- The editor ---

  const d = $("motd-dialog"), form = d.querySelector("form"), input = $("motd-text"), code = $("motd-code");
  const error = form.querySelector(".error");
  let server, can, message, start;
  let whole = null; // the blend over the whole message, which goes on as it is typed
  let undone = [], redone = []; // earlier states, and those undone, the latest last
  let lastKind = ""; // of change: typing is undone as one
  let picked = [0, 0];

  const state = () => ({ message, whole, picked });
  const current = () => write(padded(message, width), can);

  function change(kind, next, keepWhole = false) {
    if (kind !== "typing" || lastKind !== kind) undone.push(state());
    if (undone.length > 200) undone.shift();
    redone = [];
    lastKind = kind;
    if (!keepWhole) whole = null;
    message = { ...message, ...next };
    draw();
  }

  // step goes to the last state of one list, and keeps the present in the other.
  function step(from, to) {
    const was = from.pop();
    if (!was) return;
    to.push(state());
    ({ message, whole, picked } = was);
    lastKind = "";
    input.value = message.text;
    input.setSelectionRange(...picked);
    draw();
  }

  const undo = () => step(undone, redone), redo = () => step(redone, undone);

  // What the buttons change: what is selected, or everything.
  const range = () => (picked[0] < picked[1] ? picked : [0, message.text.length]);

  function draw() {
    entry($("motd-preview"), server, padded(message, width));
    // A text box has all its lines in the middle, or none.
    const middle = message.centered.every(Boolean);
    $("motd-drawn").replaceChildren(...rows(message, linesOf(message.text), picked));
    for (const x of [$("motd-drawn"), input]) x.classList.toggle("middle", middle);
    const some = message.text.slice(...picked).replaceAll("\n", " ");
    $("motd-what").textContent = some ? `Changing only “${some.length > 30 ? `${some.slice(0, 30)}…` : some}”.`
      : "Changing the whole message. Select some text to change only that.";
    const [from, to] = range();
    const used = new Set(message.looks.slice(from, to).filter((_, i) => /\S/.test(message.text[from + i])).map((x) => x.color));
    $("motd-color-now").style.setProperty("--now", used.size === 1 ? colorOf([...used][0]) : "");
    for (const b of $("motd-colors").querySelectorAll("[data-color]")) b.setAttribute("aria-pressed", used.size === 1 && used.has(b.dataset.color));
    for (const b of $("motd-styles").querySelectorAll("[data-style]")) {
      b.setAttribute("aria-pressed", hasStyle(message, from, to, styles[b.dataset.style]));
    }
    $("motd-center").setAttribute("aria-pressed", centeredHere().every((n) => message.centered[n]));
    $("motd-undo").disabled = !undone.length;
    $("motd-redo").disabled = !redone.length;
    const shown = layout(message, width).length;
    const wraps = shown > message.text.split("\n").length;
    $("motd-long").hidden = !wraps;
    $("motd-long").textContent = shown > can.lines ? "This is too long for the list, so its end is cut off."
      : "The first line is too long, so it goes on in the second.";
    if (document.activeElement !== code) code.value = current().replaceAll("\n", "\\n");
  }

  // The lines Center is about.
  function centeredHere() {
    const all = linesOf(message.text).map((_, n) => n);
    if (picked[0] === picked[1]) return all;
    return all.filter((n) => { const [from, to] = linesOf(message.text)[n]; return from < picked[1] && to > picked[0]; });
  }

  const blended = (next, name) => ({ looks: blend(next, 0, next.text.length, name) });

  // No more lines than the game shows, and nothing it has no letter for.
  const tidy = (text) => {
    const parts = text.replace(/\r\n?/g, "\n").replace(/[\0-\x09\x0b-\x1f\x7f§]/g, "").split("\n");
    return [...parts.slice(0, can.lines - 1), parts.slice(can.lines - 1).join(" ")].join("\n");
  };

  // put shows a text that is not as it was typed, with the cursor at a place.
  function put(text, at) {
    input.value = text;
    input.setSelectionRange(at, at);
    picked = [at, at];
  }

  // building is while a keyboard puts a word together, when what is in the box
  // must be left alone.
  function typing(kind, building = false) {
    const caret = input.selectionStart;
    const text = building ? input.value : tidy(input.value);
    if (text !== input.value) put(text, tidy(input.value.slice(0, caret)).length);
    const next = typed(message, text, Math.min(input.selectionStart, text.length));
    if (whole) Object.assign(next, blended(next, whole));
    picked = [input.selectionStart, input.selectionEnd];
    // A new line is centered if the one above it is.
    const centered = linesOf(text).map((_, n) => message.centered[n] ?? message.centered[n - 1] ?? false);
    change(kind, { ...next, centered }, true);
  }

  input.oninput = (e) => typing("typing", e.isComposing);
  input.addEventListener("compositionend", () => typing("typing"));
  input.addEventListener("beforeinput", (e) => {
    if (e.inputType !== "historyUndo" && e.inputType !== "historyRedo") return;
    e.preventDefault();
    if (e.inputType === "historyUndo") undo();
    else redo();
  });
  // The browser has nothing to undo once a button changed the text.
  input.onkeydown = (e) => {
    if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
    const key = e.key.toLowerCase();
    const run = key === "z" ? (e.shiftKey ? redo : undo) : key === "y" ? redo : null;
    const style = { b: "l", i: "o", u: "n" }[key];
    if (!run && !style) return;
    e.preventDefault();
    if (run) run();
    else if (can.styles.includes(style)) toggle(style);
  };
  // A message copied from elsewhere, with its codes, keeps its colors.
  input.onpaste = (e) => {
    const text = e.clipboardData?.getData("text/plain") ?? "";
    if (!text.includes("§")) return;
    e.preventDefault();
    if (input.selectionEnd - input.selectionStart === message.text.length) return load(text);
    const part = read(text, can);
    insert(tidy(part.text), part.text === tidy(part.text) ? part.looks : null);
  };
  document.addEventListener("selectionchange", () => {
    if (!d.open || document.activeElement !== input) return;
    const now = [input.selectionStart, input.selectionEnd];
    if (now[0] === picked[0] && now[1] === picked[1]) return;
    picked = now;
    lastKind = "";
    draw();
  });

  function insert(text, looks) {
    const [from, to] = picked, before = message;
    put(before.text.slice(0, from) + text + before.text.slice(to), from + text.length);
    if (tidy(input.value) !== input.value || !looks) return typing("insert");
    const next = typed(before, input.value, from + text.length);
    next.looks.splice(from, text.length, ...looks);
    change("insert", { ...next, centered: linesOf(next.text).map((_, n) => before.centered[n] ?? false) });
  }

  // load replaces the message with one in codes, as from a website: & and \n
  // are how people write § and a new line.
  function load(text, kind = "load") {
    const known = [...can.colors.map(([c]) => c), ...can.styles, "r", "x"].join("");
    text = text.replaceAll("\\n", "\n").replace(/\\u00a7/gi, "§")
      .replace(/&#([0-9a-f]{6})/gi, (_, hex) => `§x${[...hex].map((c) => `§${c}`).join("")}`)
      .replace(new RegExp(`&([${known}])`, "gi"), "§$1");
    const next = read(text, can);
    const clean = tidy(next.text);
    // Lines past the last are joined to it; the letters stay the same number.
    const looks = clean.length === next.text.length ? next.looks : typed(next, clean, clean.length).looks;
    const found = can.center ? unpadded({ text: clean, looks }, width) : { text: clean, looks, centered: [false] };
    put(found.text, found.text.length);
    change(kind, found);
  }

  function toggle(c) {
    const [from, to] = range();
    change("style", { looks: setStyle(message.looks, from, to, styles[c], !hasStyle(message, from, to, styles[c])) }, true);
  }

  // Menus open under their button, and stay inside the window.
  const menus = [...d.querySelectorAll(".motd-menu")];
  const openerOf = (menu) => d.querySelector(`[popovertarget="${menu.id}"]`);
  const close = () => { for (const menu of menus) if (menu.matches(":popover-open")) menu.hidePopover(); };
  function place(menu) {
    const at = openerOf(menu).getBoundingClientRect(), edge = 8;
    const { width: wide, height: high } = menu.getBoundingClientRect();
    menu.style.left = `${Math.max(edge, Math.min(at.left, innerWidth - wide - edge))}px`;
    menu.style.top = `${Math.max(edge, Math.min(at.bottom + 4, innerHeight - high - edge))}px`;
  }
  for (const menu of menus) {
    openerOf(menu).setAttribute("aria-expanded", false);
    menu.addEventListener("toggle", (e) => {
      const open = e.newState === "open";
      openerOf(menu).setAttribute("aria-expanded", open);
      if (open) place(menu);
    });
  }
  d.addEventListener("scroll", close);
  window.addEventListener("resize", close);

  const item = (textContent, onclick, props = {}) => el("button", { type: "button", className: "row", textContent, onclick, ...props });

  function tools() {
    const swatch = ([c, name, hex]) => {
      const b = el("button", { type: "button", className: "swatch", title: name, ariaLabel: name });
      b.style.background = hex;
      b.dataset.color = c;
      b.onclick = () => { change("color", { looks: setColor(message.looks, ...range(), c) }); close(); };
      return b;
    };
    const any = el("input", { type: "color", id: "motd-any", value: "#ff8800" });
    any.oninput = () => change(lastKind === "any" ? "typing" : "any", { looks: setColor(message.looks, ...range(), any.value) });
    any.onchange = () => { lastKind = ""; };
    $("motd-colors").replaceChildren(...can.colors.map(swatch),
      ...(can.hex ? [el("label", { className: "any-color" }, any, "Any color")] : []));

    const names = { l: ["B", "Bold"], o: ["I", "Italic"], n: ["U", "Underline"], m: ["S", "Strikethrough"], k: ["#?", "Scrambled letters that keep changing"] };
    $("motd-styles").replaceChildren(...[...can.styles].map((c) => {
      const [textContent, name] = names[c];
      const b = el("button", { type: "button", className: `tool style-${c}`, textContent, title: name, ariaLabel: name, onclick: () => toggle(c) });
      b.dataset.style = c;
      return b;
    }));

    const mix = (stops) => {
      const everything = picked[0] === picked[1];
      change("blend", { looks: blend(message, ...range(), stops) });
      if (everything) whole = stops;
    };
    const from = el("input", { type: "color", value: "#ff5f6d", ariaLabel: "First color" });
    const to = el("input", { type: "color", value: "#5ce1ff", ariaLabel: "Last color" });
    const own = () => mix([from.value, to.value]);
    from.onchange = to.onchange = own;
    $("motd-blends").replaceChildren(...blends.map(([name, smooth, steps]) => {
      const b = item("", () => { mix(can.hex ? smooth : steps); close(); });
      const shown = can.hex ? smooth : steps.map(colorOf);
      const sample = el("i");
      sample.style.background = `linear-gradient(90deg, ${can.hex ? shown.join(", ")
        : shown.flatMap((c, i) => [`${c} ${(i * 100) / shown.length}%`, `${c} ${((i + 1) * 100) / shown.length}%`]).join(", ")})`;
      b.append(sample, name);
      return b;
    }), ...(can.hex ? [el("span", { className: "own-blend" }, from, "to", to, el("button", { type: "button", className: "btn small", textContent: "Blend", onclick: own }))] : []));

    $("motd-symbols").replaceChildren(...symbols.map((c) => item(c, () => insert(c), { ariaLabel: `Add ${c}` })));
    $("motd-center").hidden = !can.center;

    $("motd-ideas").replaceChildren(...ideas(server.name).map((idea) => {
      const made = drawn(idea);
      const b = el("button", { type: "button", className: "listing-text idea", ariaLabel: `Use “${made.text.replace("\n", ", ")}”` },
        ...lines(can.center ? padded(made, width) : made));
      b.onclick = () => {
        put(made.text, made.text.length);
        change("idea", made);
        close();
      };
      return b;
    }));
  }

  // drawn is an idea as a message, in the colors this server has.
  function drawn({ lines: rows, center }) {
    let text = "", looks = [];
    rows.slice(0, can.lines).forEach((row, n) => {
      if (n) { text += "\n"; looks.push({ color: "", style: 0 }); }
      for (const [part, color, style] of row) {
        const mix = blends.find(([name]) => name === color);
        const from = text.length;
        text += part;
        looks.push(...Array(part.length).fill({ color: mix ? "" : color, style: style ? styles[style] : 0 }));
        if (mix) looks = blend({ text, looks }, from, text.length, can.hex ? mix[1] : mix[2]);
      }
    });
    return { text, looks, centered: linesOf(text).map(() => !!center) };
  }

  $("motd-center").onclick = () => {
    const here = centeredHere();
    const on = !here.every((n) => message.centered[n]);
    change("center", { centered: message.centered.map((was, n) => (here.includes(n) ? on : was)) }, true);
  };
  $("motd-clear").onclick = () => change("clear", { looks: clear(message.looks, ...range()) });
  $("motd-undo").onclick = undo;
  $("motd-redo").onclick = redo;
  code.oninput = () => load(code.value, "typing");
  code.onblur = draw;
  code.onkeydown = (e) => { if (e.key === "Enter") e.preventDefault(); };
  // Pressing a button leaves the text selected, and a phone's keyboard open.
  form.addEventListener("pointerdown", (e) => {
    if (document.activeElement === input && e.target.closest("button") && !e.target.closest(".buttons")) e.preventDefault();
  });
  d.oncancel = (e) => {
    if (e.target !== d || current() === start) return;
    e.preventDefault();
    error.textContent = "Your changes are not saved yet. Choose Save message or Cancel.";
    error.hidden = false;
  };

  // open edits a server's message: what preview takes, and save, which is given
  // the message and says what happened.
  async function open(next) {
    await fonts;
    server = next;
    can = server.can;
    whole = null;
    undone = [];
    redone = [];
    lastKind = "";
    const found = read(server.code, can);
    message = can.center ? unpadded(found, width) : { ...found, centered: linesOf(found.text).map(() => false) };
    start = current();
    d.querySelector("h2").textContent = `Message of ${server.name}`;
    $("motd-hint").textContent = can.hex || can.bedrock ? "" : "This type of server shows Minecraft's 16 colors. Paper servers and networks can show any color.";
    $("motd-hint").hidden = !$("motd-hint").textContent;
    put(message.text, message.text.length);
    tools();
    draw();
    onDialogSubmit(d, async () => { toast(await server.save(current())); });
    d.showModal();
    input.focus();
  }

  return { preview, open };
}
