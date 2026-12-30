/* The visitor chat (package ask): one box, and the newest answer under it. An
   address alone goes to the box that watches a website (watch.js), which is on
   home but out of sight, or to its page. What
   was asked and answered is kept in this tab, so it is still there after a
   sign-in here; each question is dropped two hours after it was asked. Every
   word of it is written as text, never as markup. */
(function () {
  "use strict";
  var box = document.getElementById("ask");
  if (!box) return;

  var $ = function (name) { return box.querySelector("[data-ask-" + name + "]"); };
  var form = $("form"), sign = $("sign"), left = $("left"), say = $("say"), start = $("start"), turns = $("turns"), old = $("old"), clear = $("clear");
  var site = document.getElementById("watch-url"); /* the field of that box */
  var text = form.elements.q, send = form.querySelector("button");
  var KEY = "opensi-ask", DRAFT = "opensi-ask-draft", KEEP = 2 * 60 * 60 * 1000, busy = false, asked = false, hint = text.placeholder, kept = [];

  /* ---- what is kept ---- */
  function fresh(t) { return t && Date.now() - t.at < KEEP; }
  function load() {
    kept = [];
    try {
      var d = JSON.parse(sessionStorage.getItem(KEY) || "[]");
      if (Array.isArray(d)) kept = d.filter(fresh);
    } catch (e) { /* no storage here */ }
    save();
  }
  function save() {
    try {
      if (kept.length) sessionStorage.setItem(KEY, JSON.stringify(kept.slice(-20))); else sessionStorage.removeItem(KEY);
    } catch (e) { /* no storage here */ }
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
  /* With the time it was asked: a status was true then. */
  function answered(t) {
    var said = make("div", "ask-t"), el = turn(new Date(t.at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) + " · " + t.q, said), more = make("p", "ask-more");
    String(t.a || "").split("\n").forEach(function (line) { said.appendChild(make("p", "", line)); });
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
    kept = kept.filter(fresh);
    turns.textContent = "";
    start.hidden = kept.length > 0;
    clear.hidden = !kept.length;
    old.hidden = kept.length < 2;
    old.open = false;
    if (kept.length) turns.appendChild(answered(kept[kept.length - 1]));

    var all = old.querySelector("div");
    all.textContent = "";
    kept.slice(0, -1).reverse().forEach(function (t) { all.appendChild(answered(t)); });
  }
  /* A question that waits for the sign-in is in the field after it. */
  function note(q) { try { if (q) sessionStorage.setItem(DRAFT, JSON.stringify({ at: Date.now(), q: q })); else sessionStorage.removeItem(DRAFT); } catch (e) { /* no storage here */ } }
  function tell(words) { say.textContent = words || ""; say.hidden = !words; }

  /* What comes next: another question, a sign-in, or nothing for now. The field
     stays where it takes an address all the same. */
  function offer(r) {
    var shut = r.open === false || r.next === "day";
    form.hidden = shut && !site;
    if (shut) start.hidden = true;
    text.placeholder = shut ? "yourapp.com" : kept.length && r.next !== "signin" ? "Ask another" : hint;
    sign.hidden = shut || r.next !== "signin";
    tell(r.why === "signin" || !r.why && r.next === "signin" ? "" : r.say && r.say.replace("midnight UTC", midnight()));
    if ("left" in r) left.textContent = r.of && r.left ? r.left + " of " + r.of + " questions left today. " : "";
    if (!say.hidden && r.pro && ours(r.pro.href)) { var a = make("a", "", r.pro.text); a.href = r.pro.href; say.append(" ", a); }
  }
  /* The day of the count is one of UTC: when it ends, on the visitor's clock. */
  function midnight() {
    var d = new Date();
    if (!d.getTimezoneOffset()) return "midnight UTC";
    return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() + 1)).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) + " your time";
  }
  /* The building of the visitor in the picture has the address as it is typed. */
  function follow() {
    if (!site) return;
    var v = text.value.trim();
    if (!/^(https?:\/\/)?[^\s\/?#@]+\.[a-z][a-z0-9-]*[a-z](:\d+)?([\/?#]\S*)?$/i.test(v)) v = "";
    if (site.value === v) return;
    site.value = v;
    site.dispatchEvent(new Event("input", { bubbles: true }));
  }
  /* An address of a website that is not on our list: the box for that takes it,
     or its page where there is none. */
  function watch(q) {
    if (site) { site.value = q; site.form.requestSubmit(); return; }
    var f = make("form"), i = make("input");
    f.method = "post"; f.action = "/watch"; f.hidden = true;
    i.name = "address"; i.value = q;
    f.appendChild(i); document.body.appendChild(f); f.submit();
  }
  function fit() { text.style.height = "60px"; text.style.height = Math.min(text.scrollHeight + 2, 156) + "px"; }

  /* ---- asking ---- */
  function ask(q) {
    if (busy || !(q = q.trim())) return;
    busy = asked = true;
    send.disabled = true;
    tell("");
    start.hidden = true;
    turns.textContent = "";
    turns.appendChild(turn(q, make("p", "ask-wait", "Reading")));
    clear.hidden = old.hidden = sign.hidden = true;

    var past = kept.slice(-3).map(function (t) { return t.q; }), at = Date.now();
    var over = function (r) {
      busy = false; send.disabled = false;
      if (r.watch) { draw(); offer(r); watch(q); return; }
      if (r.ok) {
        kept = kept.filter(fresh); kept.push({ at: at, q: r.q, a: r.a, links: r.links, now: r.now }); save();
        text.value = "";
      } else text.value = q; /* not answered: the words stay in the field */
      draw(); offer(r); fit(); follow();
      if (r.ok) turns.firstChild.scrollIntoView({ block: "nearest" });
      else if (!sign.hidden) { note(q); sign.querySelector("a").focus({ preventScroll: true }); }
      else if (!form.hidden) text.focus();
    };
    fetch("/ask/send", { method: "POST", credentials: "same-origin", headers: { Accept: "application/json" }, body: new URLSearchParams({ q: q, past: JSON.stringify(past) }) })
      .then(function (r) { return r.json(); })
      .then(over, function () { over({ ok: false, say: "The question didn’t get through. Check your connection and try again." }); });
  }

  form.addEventListener("submit", function (e) { e.preventDefault(); ask(text.value); });
  text.addEventListener("input", function () { fit(); follow(); });
  text.addEventListener("keydown", function (e) {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); ask(text.value); }
  });
  start.addEventListener("click", function (e) {
    var b = e.target.closest("button");
    if (b) { text.value = b.textContent; ask(b.textContent); }
  });

  clear.addEventListener("click", function () { kept = []; save(); draw(); tell(""); text.placeholder = hint; if (!form.hidden) text.focus(); });

  /* What the other box says of an address, for as long as it is out of sight. */
  document.addEventListener("opensi:watch", function (e) {
    var d = e.detail;
    send.disabled = busy = !!d.busy;
    if (d.busy) start.hidden = true;
    tell(d.busy ? "Checking " + d.name : d.error);
    if (d.again) start.hidden = kept.length > 0;
    if (d.again || d.error) { text.focus(); text.select(); }
  });

  /* ---- opening ----
     A visitor who asked before, or is signed in, is told what they can still do
     as the page opens; everybody else costs the server nothing until they ask. */
  load(); draw();
  setInterval(function () { if (!busy && kept.some(function (t) { return !fresh(t); })) { draw(); save(); } }, 60000);
  if (kept.length || "in" in box.dataset) fetch("/ask/state", { credentials: "same-origin", headers: { Accept: "application/json" } })
    .then(function (r) { return r.json(); })
    .then(function (r) {
      if (busy || asked) return;
      offer(r);
      if (r.next !== "ask" || !r.in) return;
      try { var d = JSON.parse(sessionStorage.getItem(DRAFT) || "null"); if (fresh(d) && !text.value) { text.value = d.q; fit(); } } catch (e) { /* no storage here */ }
      note("");
    }, function () { /* the first question will tell */ });
})();
