;(() => {
  const id = "aurora-store-link";
  const href = "https://store.__DOMAIN__/";
  function sync() {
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
  new MutationObserver(sync).observe(document.documentElement, { childList: true, subtree: true });
})();
