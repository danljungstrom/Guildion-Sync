// Guildion Sync page: tabs, forms without a page reload, and live status.
// The page also works without this file (plain form posts, all panels shown).
"use strict";
(function () {
  document.documentElement.classList.add("js");
  var TABS = ["guilds", "game", "settings"];
  var ALIAS = { link: "guilds", folder: "game" };
  var base = location.pathname.replace(/[^/]*$/, ""); // the secret prefix, ending in "/"

  function current() {
    var h = location.hash.slice(1);
    h = ALIAS[h] || h;
    return TABS.indexOf(h) >= 0 ? h : "guilds";
  }

  function showTab(name) {
    document.querySelectorAll(".tab[data-tab]").forEach(function (t) {
      t.setAttribute("aria-selected", t.dataset.tab === name ? "true" : "false");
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
      bind();
      showTab(current());
      return;
    }
    document.querySelectorAll("[data-live]").forEach(function (el) {
      var fresh = doc.getElementById(el.id);
      if (fresh && fresh.innerHTML !== el.innerHTML) el.replaceWith(fresh);
    });
    bind();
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

  function bind() {
    document.querySelectorAll("form[method=post]").forEach(function (f) {
      if (f.dataset.bound) return;
      f.dataset.bound = "1";
      f.addEventListener("submit", function (ev) { send(f, ev); });
    });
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
    var t = ev.target.closest(".tab[data-tab]");
    if (!t) return;
    ev.preventDefault();
    history.replaceState(null, "", "#" + t.dataset.tab);
    showTab(t.dataset.tab);
  });
  window.addEventListener("hashchange", function () {
    showTab(current());
    focusFor(location.hash.slice(1));
  });
  // Esc leaves a field, like the addon's edit boxes.
  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && document.activeElement && document.activeElement.blur) document.activeElement.blur();
  });

  bind();
  showTab(current());
  focusFor(location.hash.slice(1));
  setInterval(poll, 3000);
  document.addEventListener("visibilitychange", poll);
})();
