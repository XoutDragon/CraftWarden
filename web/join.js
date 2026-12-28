// The page players open at /join/<code>. It uses only public routes (the two for
// the invite and the panel's branding), and writes everything it is told with textContent.

const $ = (id) => document.getElementById(id);
const code = location.pathname.split("/").pop();
const base = `/api/join/${encodeURIComponent(code)}`;

function make(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

function show(info) {
  document.title = `Join ${info.name}`;
  $("name").textContent = info.name;
  const chips = [`Minecraft ${info.minecraft}`];
  if (info.loader) chips.push(`${info.loader} ${info.loaderVersion}`);
  if (info.bedrock) chips.push("Bedrock Edition");
  $("version").replaceChildren(...chips.map((textContent) => make("li", { textContent })));
  $("art").src = `/art/${info.bedrock ? "bedrock" : info.loader.toLowerCase() || "earth"}.svg`;
  // A launcher's link was checked to be https when it was saved.
  $("launchers").replaceChildren(...info.launchers.map((launcher) => {
    const card = make("li", {}, make("strong", { textContent: launcher.name }));
    if (launcher.steps) card.append(make("span", { textContent: launcher.steps }));
    if (launcher.url.startsWith("https://")) {
      card.append(make("a", { href: launcher.url, target: "_blank", rel: "noopener noreferrer", textContent: "Get it" }));
    }
    return card;
  }));
  $("launchers").hidden = !info.launchers.length;
  $("address").textContent = info.address;
  $("notes").textContent = info.notes;
  $("notes").hidden = !info.notes;
  $("updating").hidden = !info.updating;
  $("modded").hidden = !info.pack;
  $("plain").hidden = info.pack || info.updating || !!info.bedrock;
  $("pocket").hidden = !info.bedrock;
  $("download").href = `${base}/pack.mrpack`;
  $("manual").hidden = !info.manual.length;
  $("manual-list").replaceChildren(...info.manual.map((mod) => {
    const text = [mod.name, mod.version].filter(Boolean).join(" ");
    const item = make("li");
    // Only CurseForge's website is ever linked to.
    if (mod.url?.startsWith("https://www.curseforge.com/")) {
      item.append(make("a", { href: mod.url, target: "_blank", rel: "noopener noreferrer", textContent: text }));
    } else item.textContent = text;
    return item;
  }));
  $("message").hidden = true;
  $("page").hidden = false;
}

async function load() {
  let again = 0;
  try {
    const res = await fetch(base);
    const data = await res.json();
    if (res.ok) {
      show(data);
      if (data.updating) again = 15000;
    } else {
      $("message").textContent = data.error.charAt(0).toUpperCase() + data.error.slice(1);
      $("message").hidden = false;
      $("page").hidden = true;
      if (res.status !== 404) again = 60000;
    }
  } catch {
    $("message").textContent = "Couldn't reach the server's panel. Trying again…";
    $("message").hidden = false;
    again = 15000;
  }
  if (again) setTimeout(load, again);
}

// The panel's own name and logo, if an admin gave it some. The page works without.
async function brand() {
  const res = await fetch("/api/branding");
  if (!res.ok) return;
  const { name, logo } = await res.json();
  $("panel").textContent = name;
  if (logo) $("logo").src = `/api/branding/logo?v=${encodeURIComponent(logo)}`;
}

$("copy").onclick = async () => {
  try {
    await navigator.clipboard.writeText($("address").textContent);
    $("copy").textContent = "Copied";
  } catch {
    getSelection().selectAllChildren($("address")); // no clipboard over plain HTTP
  }
};

brand().catch(() => {});
load();
