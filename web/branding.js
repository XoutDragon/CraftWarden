// The panel's own name, logo and sign-in background, and the page that sets
// them. A picture is made smaller here, and checked and redrawn by CraftWarden.

const defaults = { name: "CraftWarden", logo: "", background: "" };
const pictures = {
  logo: { type: "image/png", side: 512, original: "icon.svg" },
  background: { type: "image/jpeg", side: 1920, original: "art/night.png" },
};

export function brandingPage({ $, el, api, toast, renamed }) {
  let looks = defaults;
  const address = (which) => (looks[which] ? `/api/branding/${which}?v=${looks[which]}` : pictures[which].original);

  function show(next) {
    looks = next;
    for (const node of document.querySelectorAll(".panel-name")) node.textContent = looks.name;
    for (const img of document.querySelectorAll("img.logo")) img.src = address("logo");
    document.querySelector("link[rel=icon]").href = address("logo");
    for (const scene of document.querySelectorAll(".scene")) {
      scene.classList.toggle("own", !!looks.background);
      scene.style.backgroundImage = `url("${address("background")}")`;
    }
    for (const row of rows) row.update();
    document.title = looks.name;
    renamed();
  }

  // smaller is the picture as it is sent: whole, and no larger than is shown.
  async function smaller(file, { type, side }) {
    let picture;
    try {
      picture = await createImageBitmap(file);
    } catch {
      throw new Error("That file can't be read as a picture. Try a PNG or JPEG.");
    }
    const scale = Math.min(1, side / Math.max(picture.width, picture.height));
    const size = (n) => Math.max(1, Math.round(n * scale));
    const canvas = el("canvas", { width: size(picture.width), height: size(picture.height) });
    const g = canvas.getContext("2d");
    g.imageSmoothingQuality = "high";
    g.drawImage(picture, 0, 0, canvas.width, canvas.height);
    picture.close();
    return new Promise((done, fail) => {
      canvas.toBlob((b) => (b ? done(b) : fail(new Error("That picture couldn't be made smaller. Try another."))), type, 0.9);
    });
  }

  async function send(which, method, body) {
    const res = await fetch(`/api/branding/${which}`, { method, body })
      .catch(() => { throw new Error("CraftWarden isn't responding. Check that it is still running."); });
    if (res.status === 401) location.reload();
    const answer = await res.json().catch(() => ({ error: `Request failed (${res.status})` }));
    if (!res.ok) throw new Error(answer.error.charAt(0).toUpperCase() + answer.error.slice(1));
    show(answer);
  }

  const rows = [...document.querySelectorAll("#branding [data-picture]")].map((section) => {
    const which = section.dataset.picture;
    const title = section.querySelector("h2").textContent.toLowerCase();
    const file = el("input", { type: "file", accept: "image/*", hidden: true });
    const error = el("p", { className: "error", role: "alert", hidden: true });
    const choose = el("button", { type: "button", className: "btn", textContent: "Choose a picture", ariaLabel: `Choose a picture for the ${title}` });
    const reset = el("button", { type: "button", className: "btn", textContent: "Use the original", ariaLabel: `Use the original ${title}` });
    section.append(el("div", { className: "actions" }, choose, reset, file), error);

    const attempt = async (run, done) => {
      choose.disabled = reset.disabled = true;
      error.hidden = true;
      try {
        await run();
        toast(done);
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      } finally { choose.disabled = reset.disabled = false; }
    };
    choose.onclick = () => file.click();
    file.onchange = () => {
      const [chosen] = file.files;
      if (chosen) attempt(async () => send(which, "PUT", await smaller(chosen, pictures[which])), "Picture saved.");
      file.value = "";
    };
    reset.onclick = async () => {
      await attempt(() => send(which, "DELETE"), "The original is back.");
      if (reset.hidden) choose.focus();
    };
    return { update() { reset.hidden = !looks[which]; } };
  });

  $("branding-name").onsubmit = async (e) => {
    e.preventDefault();
    try {
      show(await api("PATCH", "/branding", { name: $("branding-name-input").value }));
      fill();
      toast("Name saved.");
    } catch (err) { toast(err.message); }
  };
  const fill = () => { $("branding-name-input").value = looks.name === defaults.name ? "" : looks.name; };

  return {
    name: () => looks.name,
    // start dresses the panel. Without an answer it keeps its own looks.
    async start() { show(await api("GET", "/branding").catch(() => defaults)); },
    async load() {
      fill();
      try {
        const was = $("branding-name-input").value;
        show(await api("GET", "/branding")); // another admin may have changed it
        if ($("branding-name-input").value === was) fill();
      } catch (err) { toast(err.message); }
    },
  };
}
