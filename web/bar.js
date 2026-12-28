// The bar of pages of a server or a network. On a phone it is at the bottom of
// the screen, with room for a few pages, and More opens the others above them.

const room = 4; // beside More, on a phone

export function pageBar(bar) {
  const slots = bar.querySelector(".slots"), more = bar.querySelector(".more");
  const open = (on) => {
    bar.classList.toggle("open", on);
    more.setAttribute("aria-expanded", on);
  };
  more.onclick = () => open(!bar.classList.contains("open"));
  slots.addEventListener("click", () => open(false));
  bar.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !bar.classList.contains("open")) return;
    open(false);
    more.focus();
  });
  document.addEventListener("click", (e) => { if (!bar.contains(e.target)) open(false); });
  // Called after each change of which pages there are, or which one is shown.
  return () => {
    const there = [...slots.children].filter((x) => !x.hidden);
    const some = there.length > room + 1;
    there.forEach((x, i) => x.classList.toggle("extra", some && i >= room));
    more.hidden = !some;
    // More stands for the page shown when that one is behind it.
    more.classList.toggle("here", there.some((x) => x.matches(".extra:is([aria-current], [aria-selected=true])")));
  };
}
