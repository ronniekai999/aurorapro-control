// The Store page's script. Everything works without it; with it:
//  - the catalog's search filters the cards already on the page;
//  - a form says it's working once sent, and can't be sent twice;
//  - a review says so when its settings have changed since, and its Install
//    waits for a new review;
//  - a running op's steps and log update once a second, and the page shows
//    the result once it has ended;
//  - checks and bulk updates refresh the page when their operation ends;
//  - the log can be copied.
// It writes text only (textContent), never HTML.
"use strict";
(function () {
  function all(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  // ---- the catalog's search ----
  (function () {
    var box = document.querySelector("[data-search-box]");
    var input = document.querySelector("[data-search]");
    if (!box || !input) return;
    var cards = all("[data-app]");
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
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable)) return;
      e.preventDefault();
      input.focus();
    });
  })();

  // ---- forms: sent once, and say so ----
  all("form[data-once]").forEach(function (form) {
    var labels = [];
    form.addEventListener("submit", function (e) {
      if (form.getAttribute("data-sent")) { e.preventDefault(); return; }
      form.setAttribute("data-sent", "1");
      all("button[type=submit]", form).forEach(function (b) {
        labels.push([b, Array.prototype.slice.call(b.childNodes)]);
        b.setAttribute("aria-disabled", "true");
        if (b.getAttribute("data-busy")) b.textContent = b.getAttribute("data-busy");
      });
    });
    // Back to a page the browser kept: its forms can be sent again.
    window.addEventListener("pageshow", function (e) {
      if (!e.persisted || !form.getAttribute("data-sent")) return;
      form.removeAttribute("data-sent");
      labels.forEach(function (bl) {
        bl[0].removeAttribute("aria-disabled");
        bl[0].textContent = "";
        bl[1].forEach(function (n) { bl[0].appendChild(n); });
      });
      labels = [];
    });
  });

  // ---- a review whose settings changed since ----
  (function () {
    var settings = document.querySelector("form[data-settings]");
    var review = document.querySelector("[data-review]");
    if (!settings || !review) return;
    var stale = review.querySelector("[data-stale]");
    var install = review.querySelector("[data-install]");
    function changed() {
      if (stale) stale.hidden = false;
      if (install) install.disabled = true;
    }
    settings.addEventListener("input", changed);
    settings.addEventListener("change", changed);
  })();

  // ---- a running op ----
  (function () {
    var op = document.querySelector("[data-op]");
    if (!op || !op.hasAttribute("data-running")) return;
    var statusURL = op.getAttribute("data-status-url");
    var pageURL = op.getAttribute("data-page-url");
    var title = op.querySelector("[data-put-back-title]");
    var steps = op.querySelector("[data-steps]");
    var count = op.querySelector("[data-steps-count]");
    var log = op.querySelector("[data-log]");
    var note = op.querySelector("[data-poll-note]");
    var check = op.querySelector("template[data-check]");
    var misses = 0;

    function el(tag, cls, text) {
      var n = document.createElement(tag);
      if (cls) n.className = cls;
      if (text !== undefined) n.textContent = text;
      return n;
    }
    // A step's dot: the page's own check mark (a <template>) once done,
    // a spinner while it runs.
    function dot(done) {
      var d = el("span", "step-dot");
      d.setAttribute("aria-hidden", "true");
      if (done && check) d.appendChild(check.content.cloneNode(true));
      else if (done) d.textContent = "✓";
      else d.appendChild(el("span", "spinner spinner-small"));
      return d;
    }

    function draw(st) {
      if (st.putting_back && title) {
        var putBackTitle = title.getAttribute("data-put-back-title");
        if (title.textContent !== putBackTitle) {
          document.title = document.title.replace(title.textContent, function () { return putBackTitle; });
          title.textContent = putBackTitle;
        }
      }
      steps.textContent = "";
      st.steps.forEach(function (s) {
        var li = el("li", "step step-done");
        li.appendChild(dot(true));
        var t = el("span", "step-text");
        t.appendChild(el("span", "step-title", s.title));
        if (s.detail) t.appendChild(el("span", "step-detail", s.detail));
        li.appendChild(t);
        steps.appendChild(li);
      });
      if (st.working) {
        var li = el("li", "step step-now");
        li.appendChild(dot(false));
        var t = el("span", "step-text");
        t.appendChild(el("span", "step-title", st.working + "…"));
        li.appendChild(t);
        steps.appendChild(li);
      }
      if (count) count.textContent = st.steps.length + " done";
      var atEnd = log.scrollTop + log.clientHeight >= log.scrollHeight - 8;
      log.textContent = "";
      st.log.forEach(function (l) {
        log.appendChild(el("span", "line" + (l.tone ? " line-" + l.tone : ""), l.text));
        log.appendChild(document.createTextNode("\n"));
      });
      if (atEnd) log.scrollTop = log.scrollHeight;
    }

    function poll() {
      fetch(statusURL, { credentials: "same-origin", headers: { "Accept": "application/json" }, cache: "no-store", redirect: "error" })
        .then(function (r) {
          if (!r.ok) throw new Error("status " + r.status);
          return r.json();
        })
        .then(function (st) {
          misses = 0;
          if (note) note.hidden = true;
          if (!st.running) {
            // It has ended: the op's own page says how.
            if (location.pathname === pageURL) location.reload();
            else location.replace(pageURL);
            return;
          }
          draw(st);
          setTimeout(poll, 1000);
        })
        .catch(function () {
          misses++;
          if (note) {
            note.hidden = false;
            note.textContent = misses < 5
              ? "Lost touch with the Store page for a moment; trying again. The operation carries on either way."
              : "Can't reach the Store page. The operation carries on on the server: reload this page (you may need to sign in to Tinyauth again).";
          }
          setTimeout(poll, Math.min(1000 * misses, 5000));
        });
    }
    setTimeout(poll, 1000);
  })();

  // ---- check and Update all progress ----
  (function () {
    var progress = document.querySelector("[data-update-poll]");
    var cooldown = document.querySelector("[data-update-cooldown]");
    if (cooldown) {
      setTimeout(function () { location.replace("/updates"); }, Number(cooldown.getAttribute("data-update-cooldown")));
    }
    if (!progress) return;
    var note = document.querySelector("[data-update-poll-note]");
    var initialProgress = progress.getAttribute("data-update-progress");
    function poll() {
      fetch(progress.getAttribute("data-update-poll"), { credentials: "same-origin", cache: "no-store", redirect: "error" })
        .then(function (response) {
          if (!response.ok) throw new Error("status " + response.status);
          return response.json();
        })
        .then(function (state) {
          if (note) note.hidden = true;
          if (state.running === false || (initialProgress !== null && state.progress !== Number(initialProgress))) {
            // A rate-limited check can have rendered this page on a POST.
            location.replace(progress.getAttribute("data-update-return"));
          } else setTimeout(poll, 3000);
        })
        .catch(function () {
          if (note) note.hidden = false;
          setTimeout(poll, 5000);
        });
    }
    setTimeout(poll, 3000);
  })();

  // ---- copy the log ----
  (function () {
    var button = document.querySelector("[data-copy]");
    var log = document.querySelector("[data-log]");
    if (!button || !log || !navigator.clipboard) return;
    var label = button.querySelector("[data-copy-label]");
    button.hidden = false;
    button.addEventListener("click", function () {
      navigator.clipboard.writeText(log.textContent).then(function () {
        if (label) label.textContent = "Copied";
        setTimeout(function () { if (label) label.textContent = "Copy log"; }, 2000);
      }, function () {
        if (label) label.textContent = "Couldn't copy";
      });
    });
  })();
})();
