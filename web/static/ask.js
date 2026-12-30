/* The visitor chat (package ask): one box, and the newest answer under it. What
   was asked and answered stays in this browser for two hours, so it is still
   there after a sign-in, in this tab or another. Every word of it is written as
   text, never as markup. */
(function () {
  "use strict";
  var box = document.getElementById("ask");
  if (!box) return;

  var $ = function (name) { return box.querySelector("[data-ask-" + name + "]"); };
  var form = $("form"), sign = $("sign"), say = $("say"), start = $("start"), turns = $("turns");
  var text = form.elements.q, send = form.querySelector("button");
  var KEY = "opensi-ask", KEEP = 2 * 60 * 60 * 1000, busy = false, asked = false, hint = text.placeholder, kept = [];

  /* ---- what is kept ---- */
  function load() {
    kept = [];
    try {
      var d = JSON.parse(localStorage.getItem(KEY) || "null");
      if (d && Date.now() - d.at < KEEP && Array.isArray(d.turns)) kept = d.turns;
      else localStorage.removeItem(KEY);
    } catch (e) { /* a private window */ }
  }
  function save() {
    try {
      if (kept.length) localStorage.setItem(KEY, JSON.stringify({ at: Date.now(), turns: kept.slice(-20) })); else localStorage.removeItem(KEY);
    } catch (e) { /* a private window */ }
  }

  /* ---- drawing ---- */
  function make(tag, name, words) {
    var el = document.createElement(tag);
    if (name) el.className = name;
    if (words) el.textContent = words;
    return el;
  }
  /* Only pages of this site: a path, and nothing that could be another host. */
  function ours(href) { return /^\/(?![\/\\])[\w\-.\/#?=&%]*$/.test(href || ""); }
  function turn(q, a) {
    var t = make("div", "ask-turn");
    t.appendChild(make("p", "ask-q", q));
    t.appendChild(a);
    return t;
  }
  function answered(t) {
    var el = turn(t.q, make("p", "ask-t", t.a)), more = make("p", "ask-more");
    (t.now || []).concat(t.links || []).forEach(function (l) {
      if (!ours(l.href)) return;
      var a = make("a");
      a.href = l.href;
      if (l.name) {
        a.appendChild(make("i", /^[a-z-]+$/.test(l.slug) ? l.slug : ""));
        a.appendChild(document.createTextNode(l.name + ": " + l.label + (l.read ? ", read " + l.read : "")));
      } else a.textContent = l.text;
      more.appendChild(a);
    });
    if (more.firstChild) el.appendChild(more);
    return el;
  }
  function draw() {
    turns.textContent = "";
    start.hidden = kept.length > 0;
    text.placeholder = kept.length ? "Ask another" : hint;
    if (!kept.length) { box.removeAttribute("data-on"); return; }
    box.setAttribute("data-on", "");
    turns.appendChild(answered(kept[kept.length - 1]));

    var foot = make("div", "ask-old"), clear = make("button", "", kept.length > 1 ? "Clear all" : "Clear");
    clear.type = "button";
    clear.addEventListener("click", function () { kept = []; save(); draw(); if (!form.hidden) text.focus(); });
    if (kept.length > 1) {
      var old = make("details"), all = make("div");
      old.appendChild(make("summary", "", "Earlier questions"));
      kept.slice(0, -1).reverse().forEach(function (t) { all.appendChild(answered(t)); });
      old.appendChild(all);
      foot.appendChild(old);
    }
    foot.appendChild(clear);
    turns.appendChild(foot);
  }
  function tell(words) { say.textContent = words || ""; say.hidden = !words; }

  /* What comes next: another question, a sign-in, or nothing for now. */
  function offer(r) {
    var shut = r.open === false || r.next === "day", signin = !shut && r.next === "signin";
    form.hidden = shut || signin;
    sign.hidden = !signin;
    if (shut) start.hidden = true;
    if (signin) sign.querySelector("span").textContent = r.say || "";
    tell(signin ? "" : r.say);
  }
  function fit() { text.style.height = "52px"; text.style.height = Math.min(text.scrollHeight + 2, 144) + "px"; }

  /* ---- asking ---- */
  function ask(q) {
    if (busy || !(q = q.trim())) return;
    busy = asked = true;
    send.disabled = true;
    tell("");
    start.hidden = true;
    turns.textContent = "";
    turns.appendChild(turn(q, make("p", "ask-wait", "Reading")));
    box.setAttribute("data-on", "");

    var past = kept.slice(-3).map(function (t) { return { q: t.q, a: t.a, m: t.m }; });
    var over = function (r) {
      busy = false; send.disabled = false;
      if (r.ok) {
        load(); kept.push({ q: r.q, a: r.a, m: r.m, links: r.links, now: r.now }); save();
        text.value = "";
      } else text.value = q; /* not answered: the words stay in the field */
      draw(); offer(r); fit();
      if (r.ok) turns.firstChild.scrollIntoView({ block: "nearest" });
      else if (!form.hidden) text.focus();
    };
    fetch("/ask/send", { method: "POST", credentials: "same-origin", headers: { Accept: "application/json" }, body: new URLSearchParams({ q: q, past: JSON.stringify(past) }) })
      .then(function (r) { return r.json(); })
      .then(over, function () { over({ ok: false, say: "The question didn’t get through. Check your connection and try again." }); });
  }

  form.addEventListener("submit", function (e) { e.preventDefault(); ask(text.value); });
  text.addEventListener("input", fit);
  text.addEventListener("keydown", function (e) {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); ask(text.value); }
  });
  start.addEventListener("click", function (e) {
    var b = e.target.closest("button");
    if (b) { text.value = b.textContent; ask(b.textContent); }
  });

  /* ---- opening ----
     A visitor who asked before is told what they can still do as the page opens;
     everybody else costs the server nothing until they ask. */
  load(); draw();
  if (kept.length) fetch("/ask/state", { credentials: "same-origin", headers: { Accept: "application/json" } })
    .then(function (r) { return r.json(); })
    .then(function (r) { if (!busy && !asked) offer(r); }, function () { /* the first question will tell */ });
})();
