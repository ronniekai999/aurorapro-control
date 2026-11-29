// The Store page's script: the catalog's search, which filters the cards
// already on the page (it asks the server nothing). Without it, the page
// works the same with the search box hidden.
"use strict";
(function () {
  var box = document.querySelector("[data-search-box]");
  var input = document.querySelector("[data-search]");
  if (!box || !input) return;
  var cards = Array.prototype.slice.call(document.querySelectorAll("[data-app]"));
  var count = document.querySelector("[data-search-count]");
  var empty = document.querySelector("[data-search-empty]");
  box.hidden = false;

  function filter() {
    var words = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    var shown = 0;
    cards.forEach(function (card) {
      var text = card.getAttribute("data-search-text") || "";
      var match = words.every(function (w) { return text.indexOf(w) !== -1; });
      card.hidden = !match;
      if (match) shown++;
    });
    if (count) count.textContent = "Showing " + shown + " of " + cards.length;
    if (empty) empty.hidden = shown !== 0;
  }
  input.addEventListener("input", filter);

  // "/" jumps to the search, as the mockup's key hint says.
  document.addEventListener("keydown", function (e) {
    if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
    var t = e.target;
    if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable)) return;
    e.preventDefault();
    input.focus();
  });
})();
