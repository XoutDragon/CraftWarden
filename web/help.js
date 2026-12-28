// The Help page. Its text is in help.html, which is fetched when it is opened.

export function helpPage({ $, toast }) {
  // Looks in the text of the topics, and opens those it is in.
  $("help-find").oninput = () => {
    const words = $("help-find").value.toLowerCase().split(/\s+/).filter(Boolean);
    const topics = [...$("help-text").querySelectorAll("details")];
    for (const topic of topics) {
      const text = topic.textContent.toLowerCase();
      topic.hidden = !words.every((w) => text.includes(w));
      topic.open = words.length > 0 && !topic.hidden;
    }
    $("help-none").hidden = !topics.length || topics.some((topic) => !topic.hidden);
  };

  return {
    async load() {
      if ($("help-text").childElementCount) return;
      try {
        const res = await fetch("help.html");
        if (!res.ok) throw new Error();
        const text = new DOMParser().parseFromString(await res.text(), "text/html");
        for (const a of text.querySelectorAll("a[href^=http]")) { a.target = "_blank"; a.rel = "noreferrer"; }
        $("help-text").replaceChildren(...text.body.childNodes);
      } catch { toast("Help could not be loaded. Check that CraftWarden is still running."); }
    },
  };
}
