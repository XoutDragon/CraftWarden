// The message in Minecraft's server list as text with a style for each letter:
// reading and writing § codes, coloring, and how wide the game draws it.
// Nothing here touches the page.

// Minecraft's own colors.
export const colors = [
  ["0", "Black", "#000000"], ["8", "Dark gray", "#555555"], ["7", "Gray", "#aaaaaa"], ["f", "White", "#ffffff"],
  ["4", "Dark red", "#aa0000"], ["c", "Red", "#ff5555"], ["6", "Gold", "#ffaa00"], ["e", "Yellow", "#ffff55"],
  ["2", "Dark green", "#00aa00"], ["a", "Green", "#55ff55"], ["3", "Dark aqua", "#00aaaa"], ["b", "Aqua", "#55ffff"],
  ["1", "Dark blue", "#0000aa"], ["9", "Blue", "#5555ff"], ["5", "Dark purple", "#aa00aa"], ["d", "Pink", "#ff55ff"],
];
// Those only Bedrock Edition has. It uses the letters m and n for two of them,
// so it has no strikethrough and no underline.
export const bedrockColors = [
  ["g", "Minecoin gold", "#ddd605"], ["p", "Gold ingot", "#deb12d"], ["v", "Resin", "#eb7114"], ["n", "Copper", "#b4684d"],
  ["m", "Redstone", "#971607"], ["h", "Quartz", "#e3d4d1"], ["i", "Iron", "#cecaca"], ["j", "Netherite", "#443a3b"],
  ["q", "Emerald", "#47a036"], ["s", "Diamond", "#2cbaa8"], ["t", "Lapis", "#21497b"], ["u", "Amethyst", "#9a5cc6"],
];
const hexOf = new Map([...colors, ...bedrockColors].map(([code, , hex]) => [code, hex]));
export const colorOf = (color) => hexOf.get(color) ?? (color || "#808080"); // the list's own gray

export const styles = { k: 1, l: 2, m: 4, n: 8, o: 16 }; // scrambled, bold, struck, underlined, italic
const plain = { color: "", style: 0 };
const same = (a, b) => a.color === b.color && a.style === b.style;

// What a server can show. Only Paper and Velocity turn a code into any color;
// others send the codes on, and the game knows 16.
export const abilities = {
  any: { hex: true, lines: 2, center: true, colors, styles: "lonmk" },
  basic: { hex: false, lines: 2, center: true, colors, styles: "lonmk" },
  bedrock: { hex: false, lines: 1, center: false, bedrock: true, colors: [...colors, ...bedrockColors], styles: "lok" },
};

// A message is {text, looks, centered}: looks has one for each unit of text,
// and centered one for each line.
export function read(code, can) {
  let text = "", now = plain;
  const looks = [];
  for (let i = 0; i < code.length; i++) {
    if (code[i] !== "§" || i + 1 === code.length) {
      text += code[i];
      looks.push(now);
      continue;
    }
    const hex = can.hex && /^§x((?:§[0-9a-f]){6})/i.exec(code.slice(i, i + 14));
    const c = code[++i].toLowerCase();
    if (hex) {
      now = { color: `#${hex[1].replaceAll("§", "").toLowerCase()}`, style: 0 };
      i += 12;
    } else if (can.colors.some(([x]) => x === c)) now = { color: c, style: can.bedrock ? now.style : 0 };
    else if (c === "r") now = plain;
    else if (can.styles.includes(c)) now = { ...now, style: now.style | styles[c] };
  }
  return { text, looks };
}

export function write({ text, looks }, can) {
  let out = "", now = plain;
  for (let i = 0; i < text.length; i++) {
    const next = looks[i];
    // The color of a space can't be seen, unless it has a line.
    const hidden = /\s/.test(text[i]) && next.style === now.style && !(next.style & (styles.m | styles.n));
    if (!same(next, now) && !hidden) {
      let style = next.style;
      if (next.color === now.color && (next.style & now.style) === now.style) style &= ~now.style;
      else {
        // A color ends every style, but not on Bedrock.
        if (!next.color || (can.bedrock && now.style & ~next.style)) out += "§r";
        if (next.color[0] === "#") out += `§x${[...next.color.slice(1)].map((c) => `§${c}`).join("")}`;
        else if (next.color) out += `§${next.color}`;
        if (can.bedrock && !(now.style & ~next.style) && next.color) style &= ~now.style;
      }
      for (const [code, bit] of Object.entries(styles)) if (style & bit) out += `§${code}`;
      now = next;
    }
    out += text[i];
  }
  return out;
}

// The units each line of a text is in, as [start, end].
export function linesOf(text) {
  let at = 0;
  return text.split("\n").map((line) => {
    const range = [at, at + line.length];
    at += line.length + 1;
    return range;
  });
}

// --- Coloring ---

const paint = (looks, from, to, change) => looks.map((x, i) => (i >= from && i < to ? { ...x, ...change(x, i) } : x));
export const setColor = (looks, from, to, color) => paint(looks, from, to, () => ({ color }));
export const clear = (looks, from, to) => paint(looks, from, to, () => plain);

export function hasStyle({ text, looks }, from, to, bit) {
  let some = false;
  for (let i = from; i < to; i++) {
    if (text[i] === "\n") continue;
    if (!(looks[i].style & bit)) return false;
    some = true;
  }
  return some;
}
export const setStyle = (looks, from, to, bit, on) => paint(looks, from, to, (x) => ({ style: on ? x.style | bit : x.style & ~bit }));

// stops are hex colors to go through, or codes to take in turn. Each line goes
// through all of them.
export function blend({ text, looks }, from, to, stops) {
  const out = [...looks];
  const smooth = stops[0][0] === "#";
  for (const [start, end] of linesOf(text)) {
    const first = Math.max(start, from), last = Math.min(end, to);
    for (let i = first; i < last; i++) {
      // Both halves of a symbol get one color.
      const low = i > first && /[\udc00-\udfff]/.test(text[i]);
      if (low) out[i] = { ...out[i], color: out[i - 1].color };
      else if (smooth) out[i] = { ...out[i], color: between(stops, (i - first) / Math.max(1, last - first - 1)) };
      else out[i] = { ...out[i], color: stops[Math.floor(((i - first) * stops.length) / (last - first))] };
    }
  }
  return out;
}

function between(stops, t) {
  const at = Math.min(stops.length - 2, Math.floor(t * (stops.length - 1)));
  const part = t * (stops.length - 1) - at;
  const channel = (hex, n) => parseInt(hex.slice(1 + 2 * n, 3 + 2 * n), 16);
  return `#${[0, 1, 2].map((n) => Math.round(channel(stops[at], n) * (1 - part) + channel(stops[at + 1], n) * part)
    .toString(16).padStart(2, "0")).join("")}`;
}

// --- Typing ---

// typed is the message after its text became next, with the cursor at caret:
// what stayed keeps its look, and what is new gets that of the letter before.
export function typed({ text, looks }, next, caret) {
  const tail = Math.min(next.length - caret, text.length);
  let end = 0;
  while (end < tail && text[text.length - 1 - end] === next[next.length - 1 - end]) end++;
  let start = 0;
  const most = Math.min(text.length, next.length) - end;
  while (start < most && text[start] === next[start]) start++;
  const look = looks[start - 1] ?? looks[start] ?? plain;
  const added = Array(next.length - start - end).fill(look);
  return { text: next, looks: [...looks.slice(0, start), ...added, ...looks.slice(text.length - end)] };
}

// --- Width ---

export const room = 270; // pixels of the game a line has

// layout breaks a message into the lines the game shows. width says how many
// pixels a letter takes.
export function layout({ text, looks }, width) {
  const out = [];
  for (const [start, end] of linesOf(text)) {
    let from = start, x = 0, space = -1;
    for (let i = start; i < end; i++) {
      if (text[i] === " ") space = i;
      x += width(text, i, looks[i]);
      if (x <= room) continue;
      const at = space > from ? space : Math.max(i, from + 1);
      out.push([from, at]);
      from = space > from ? at + 1 : at;
      i = from - 1;
      x = 0;
      space = -1;
    }
    out.push([from, end]);
  }
  return out;
}

// padding is how many spaces put a line in the middle. A space is 4 wide.
function padding({ text, looks }, [start, end], width) {
  let total = 0;
  for (let i = start; i < end; i++) total += width(text, i, looks[i]);
  return total && total < room ? Math.round((room - total) / 2 / 4) : 0;
}

// padded puts the spaces in front of the lines that are centered.
export function padded(message, width) {
  let text = "";
  const looks = [];
  linesOf(message.text).forEach(([start, end], n) => {
    if (n) { text += "\n"; looks.push(message.looks[start - 1]); }
    const spaces = message.centered[n] ? padding(message, [start, end], width) : 0;
    text += " ".repeat(spaces) + message.text.slice(start, end);
    looks.push(...Array(spaces).fill(plain), ...message.looks.slice(start, end));
  });
  return { text, looks };
}

// unpadded finds the lines that are in the middle, and takes their spaces off.
export function unpadded(message, width) {
  let text = "";
  const looks = [], centered = [];
  linesOf(message.text).forEach(([start, end], n) => {
    if (n) { text += "\n"; looks.push(message.looks[start - 1]); }
    const spaces = /^ */.exec(message.text.slice(start, end))[0].length;
    centered[n] = spaces > 0 && Math.abs(spaces - padding(message, [start + spaces, end], width)) <= 1;
    const from = centered[n] ? start + spaces : start;
    text += message.text.slice(from, end);
    looks.push(...message.looks.slice(from, end));
  });
  return { text, looks, centered };
}
