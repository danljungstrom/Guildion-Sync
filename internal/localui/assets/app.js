// Guildion Sync page: the rail, forms without a page reload, and live status.
// The page also works without this file (plain form posts, all panels shown).
"use strict";
(function () {
  document.documentElement.classList.add("js");
  var TABS = ["guilds", "game", "settings"];
  var ALIAS = { link: "guilds", folder: "game" };
  var base = location.pathname.replace(/[^/]*$/, ""); // the secret prefix, ending in "/"
  // In the app window (WebKitGTK) the window's own controls are message
  // handlers; in a browser they are missing and the page draws none.
  var wk = window.webkit && window.webkit.messageHandlers;
  var native = !!(wk && wk.gsDrag);
  if (native) document.documentElement.classList.add("native");
  function win(name, value) {
    if (native && wk[name]) wk[name].postMessage(value === undefined ? "" : value);
  }

  function current() {
    var h = location.hash.slice(1);
    h = ALIAS[h] || h;
    return TABS.indexOf(h) >= 0 ? h : "guilds";
  }

  function showTab(name) {
    document.querySelectorAll(".nav[data-tab]").forEach(function (t) {
      if (t.dataset.tab === name) t.setAttribute("aria-current", "page");
      else t.removeAttribute("aria-current");
    });
    document.querySelectorAll(".panel").forEach(function (p) {
      p.classList.toggle("on", p.id === "panel-" + name);
    });
  }

  function focusFor(hash) {
    var f = { link: "site", folder: "path" }[hash];
    var el = f && document.getElementById(f);
    if (el) el.focus();
  }

  function gone(on) {
    var g = document.getElementById("gone");
    if (g) g.classList.toggle("on", on);
  }

  // Replaces the parts of the page marked data-live with the same parts of
  // `doc`; with all=true, the whole #app (after a form was sent).
  function swap(doc, all) {
    if (all) {
      var next = doc.getElementById("app");
      if (next) document.getElementById("app").replaceWith(next);
      showTab(current());
      fit();
      return;
    }
    document.querySelectorAll("[data-live]").forEach(function (el) {
      var fresh = doc.getElementById(el.id);
      // A button asking "Really unlink?" keeps its question until it is answered.
      if (!fresh || el.querySelector("[data-armed='1']")) return;
      if (fresh.innerHTML !== el.innerHTML) el.replaceWith(fresh);
    });
    fit();
  }

  // fit asks the window for the height that shows the tallest page without
  // scrolling, and never less than the default; the window keeps within the
  // screen.
  var MIN_HEIGHT = 640;
  var fitted = 0;
  function fit() {
    if (!native) return;
    var main = document.querySelector("main");
    var panels = document.querySelectorAll(".panel");
    if (!main || !panels.length) return;
    var on = document.querySelector(".panel.on");
    main.classList.add("measure");
    var tallest = 0;
    panels.forEach(function (p) {
      panels.forEach(function (q) { q.classList.toggle("on", q === p); });
      tallest = Math.max(tallest, main.offsetHeight);
    });
    panels.forEach(function (q) { q.classList.toggle("on", q === on); });
    main.classList.remove("measure");
    var need = Math.max(MIN_HEIGHT, Math.ceil(main.offsetTop + tallest));
    if (need !== fitted) {
      fitted = need;
      win("gsSize", need);
    }
  }

  function parse(text) {
    return new DOMParser().parseFromString(text, "text/html");
  }

  var busy = false;

  function send(form, ev) {
    ev.preventDefault();
    if (busy) return;
    if (form.dataset.confirm && form.dataset.armed !== "1") {
      // First click arms, second click sends.
      var b = form.querySelector("button");
      form.dataset.armed = "1";
      b.dataset.text = b.textContent;
      b.textContent = form.dataset.confirm;
      b.classList.add("danger");
      setTimeout(function () {
        if (!form.isConnected) return;
        form.dataset.armed = "";
        b.textContent = b.dataset.text;
        b.classList.remove("danger");
      }, 4000);
      return;
    }
    busy = true;
    var buttons = form.querySelectorAll("button");
    buttons.forEach(function (b) { b.disabled = true; });
    var wait = form.querySelector("[data-wait]");
    if (wait) { wait.dataset.text = wait.textContent; wait.textContent = wait.dataset.wait; }
    fetch(form.getAttribute("action"), {
      method: "POST",
      body: new URLSearchParams(new FormData(form)),
      credentials: "same-origin",
    })
      .then(function (r) {
        if (!r.ok) throw new Error(r.status);
        return r.text();
      })
      .then(function (text) {
        gone(false);
        swap(parse(text), true);
        var msg = document.querySelector(".panel.on .msg");
        if (msg) msg.scrollIntoView({ block: "nearest" });
      })
      .catch(function () {
        gone(true);
        buttons.forEach(function (b) { b.disabled = false; });
        if (wait) wait.textContent = wait.dataset.text;
      })
      .finally(function () { busy = false; });
  }

  function poll() {
    if (document.hidden || busy) return;
    fetch(base, { credentials: "same-origin", cache: "no-store" })
      .then(function (r) {
        if (!r.ok) throw new Error(r.status);
        return r.text();
      })
      .then(function (text) {
        gone(false);
        if (!busy) swap(parse(text), false);
      })
      .catch(function () { gone(true); });
  }

  document.addEventListener("click", function (ev) {
    var c = ev.target.closest("[data-wctl]");
    if (c) { win(c.dataset.wctl); return; }
    var f = ev.target.closest("[data-focus]");
    if (f) {
      ev.preventDefault();
      showTab(current());
      var el = document.getElementById(f.dataset.focus);
      if (el) { el.scrollIntoView({ block: "center" }); el.focus(); }
      return;
    }
    var t = ev.target.closest(".nav[data-tab]");
    if (!t) return;
    ev.preventDefault();
    history.replaceState(null, "", "#" + t.dataset.tab);
    showTab(t.dataset.tab);
  });
  window.addEventListener("hashchange", function () {
    showTab(current());
    focusFor(location.hash.slice(1));
  });
  // Esc leaves a field, like the addon's edit boxes; Ctrl+W closes the window.
  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && document.activeElement && document.activeElement.blur) document.activeElement.blur();
    if (ev.ctrlKey && (ev.key === "w" || ev.key === "W")) { ev.preventDefault(); win("gsClose"); }
  });
  // The banner moves the window; a double click maximizes it.
  function handle(ev) {
    return ev.target.closest(".banner") && !ev.target.closest("button, a, input, form, .wctl");
  }
  // Timed here: once a move has started, the page may not see the click end.
  var lastDown = 0;
  document.addEventListener("mousedown", function (ev) {
    if (!native || ev.button !== 0 || !handle(ev)) return;
    ev.preventDefault();
    var now = Date.now();
    if (now - lastDown < 400) { lastDown = 0; win("gsMax"); return; }
    lastDown = now;
    win("gsDrag");
  });

  // On the document, so parts that poll() replaces need no binding, and stay
  // equal to the server's copy until something really changed.
  document.addEventListener("submit", function (ev) { send(ev.target, ev); });

  win("gsReady"); // the window answers with html.round when its corners are round
  showTab(current());
  focusFor(location.hash.slice(1));
  if (document.fonts && document.fonts.ready) document.fonts.ready.then(fit); else fit();
  setInterval(poll, 3000);
  document.addEventListener("visibilitychange", poll);
})();
