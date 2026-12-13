;(() => {
  const id = "aurora-store-link";
  const href = "https://store.__DOMAIN__/";
  // Homepage 2.10 hardcodes the dynamic-list placeholder. Only the empty
  // row has one cell. A real title (even "No items found") has a time cell.
  function syncStreams() {
    for (const card of document.querySelectorAll(".service[data-name] > .service-card")) {
      const name = card.parentElement.dataset.name.replaceAll(" ", "").toLowerCase();
      if (name !== "aurora" && name !== "aurorapro") continue;
      const widgets = card.querySelectorAll(":scope > .service-container");
      const [counts, list] = widgets;
      if (widgets.length !== 2 || counts.nextElementSibling !== list) continue;
      const labels = Array.from(counts.querySelectorAll(".service-block-label"), el => el.textContent.trim());
      if (labels.join("|") !== "Movies|Shows|Streams") continue;
      const cell = list.querySelector(":scope > div:only-child > div:only-child > div:only-child");
      if (!cell || cell.childElementCount) continue;
      const count = counts.querySelectorAll(".service-block-value")[2]?.textContent.trim();
      if (count === "0" && cell.textContent === "No items found") {
        cell.textContent = "No active streams";
      } else if (count !== "0" && cell.textContent === "No active streams") {
        // The counts and list refresh independently.
        cell.textContent = "No items found";
      }
    }
  }

  function sync() {
    if ("__STREAM_LABEL__" !== "off") syncStreams();
    const tabs = document.querySelector('#tabs [role="tablist"]');
    const link = document.getElementById(id);
    if (!tabs) {
      if (link) link.remove();
      return;
    }
    if (link && link.previousElementSibling === tabs) return;
    const anchor = link || document.createElement("a");
    anchor.id = id;
    anchor.href = href;
    anchor.textContent = "Store";
    anchor.className = "text-theme-700 dark:text-theme-200 rounded-md hover:bg-theme-100/20 dark:hover:bg-white/5";
    const mark = document.createElement("img");
    mark.src = "/icons/aurorapro/store.svg";
    mark.alt = "";
    mark.width = mark.height = 20;
    anchor.prepend(mark);
    // Keep the external link out of Homepage's keyboard-controlled tab list.
    tabs.after(anchor);
  }
  sync();
  new MutationObserver(sync).observe(document.documentElement, { childList: true, characterData: true, subtree: true });
})();
