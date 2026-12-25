// The calendar of problem days. Every day and every notice is in the page
// already: this only filters them, so the page works without it.
(function () {
  "use strict";
  var root = document.getElementById("pd");
  if (!root) return;

  var $ = function (id) { return document.getElementById(id); };
  var cells = [].slice.call(root.querySelectorAll(".pd-grid > a"));
  var boxes = [].slice.call(root.querySelectorAll("#pd-picks input"));
  var all = boxes.map(function (b) { return b.value; });
  var names = {};
  boxes.forEach(function (b) { names[b.value] = b.getAttribute("data-name"); });
  var year = root.getAttribute("data-year"), through = root.getAttribute("data-through");
  var open = null, now = null;

  function list(attr) { return attr ? attr.split(" ") : []; }
  function join(words, last) {
    return words.length < 2 ? words.join("") : words.slice(0, -1).join(", ") + " " + last + " " + words[words.length - 1];
  }

  // count is the pure part: what each day shows for the companies picked.
  function count(days, picked) {
    var out = { days: days.length, any: 0, all: 0, each: {}, marks: [] };
    picked.forEach(function (c) { out.each[c] = 0; });
    days.forEach(function (d) {
      var hit = d.problems.filter(function (c) { return picked.indexOf(c) >= 0; });
      var small = d.smaller.some(function (c) { return picked.indexOf(c) >= 0; });
      hit.forEach(function (c) { out.each[c]++; });
      if (hit.length) out.any++;
      if (picked.length > 1 && hit.length === picked.length) out.all++;
      out.marks.push(hit.length > 1 ? "both" : hit.length ? "one" : small ? "small" : "quiet");
    });
    return out;
  }

  var days = cells.map(function (a) {
    return { problems: list(a.getAttribute("data-c")), smaller: list(a.getAttribute("data-s")), a: a, label: a.getAttribute("aria-label").split(":")[0] };
  });

  // On a phone the year is a strip a month, and one month is open under them.
  var months = [].slice.call(root.querySelectorAll(".pd-month")).map(function (m) {
    var b = document.createElement("button"), n = document.createElement("b"), name = m.querySelector("h2").textContent;
    b.type = "button";
    b.setAttribute("aria-label", name);
    n.textContent = name.slice(0, 3);
    b.append(n);
    var bars = [].slice.call(m.querySelectorAll(".pd-grid > a, .pd-grid > .pd-unread")).map(function (cell) {
      var i = document.createElement("i");
      b.append(i);
      return { i: i, cell: cell };
    });
    b.addEventListener("click", function () { month(m); m.scrollIntoView({ block: "nearest" }); });
    $("pd-months").append(b);
    return { el: m, b: b, bars: bars };
  });

  function month(m) {
    months.forEach(function (x) {
      x.el.classList.toggle("pd-on", x.el === m);
      x.b.setAttribute("aria-pressed", String(x.el === m));
    });
    if (open && !m.contains(open)) hide(true);
  }

  function picked() { return boxes.filter(function (b) { return b.checked; }).map(function (b) { return b.value; }); }

  function sentence(r, p) {
    return join(p.map(function (c) { return names[c]; }), "or") + " had a problem notice open on " + r.any + " of " + r.days + " days in " + year;
  }

  function draw() {
    var p = picked();
    boxes.forEach(function (b) { b.disabled = p.length === 1 && b.checked; }); // one stays on
    now = count(days, p);
    days.forEach(function (d, i) {
      var m = now.marks[i], hit = d.problems.filter(function (c) { return p.indexOf(c) >= 0; });
      d.a.className = "pd-" + m;
      d.a.setAttribute("aria-label", d.label + ": " + (hit.length ? join(hit.map(function (c) { return names[c]; }), "and") + " had a problem open" : m === "small" ? "only an uncounted notice" : "nothing posted"));
    });
    months.forEach(function (m) { m.bars.forEach(function (b) { b.i.className = b.cell.className; }); });
    var say = sentence(now, p), cut = say.lastIndexOf(" on ") + 4, end = document.createElement("span");
    end.className = "nb"; // the count and the year stay on one line
    end.textContent = say.slice(cut);
    $("pd-say").replaceChildren(say.slice(0, cut), end);
    $("pd-key-both").parentNode.hidden = p.length < 2;
    $("pd-key-one").textContent = p.length < 2 ? "Had a problem" : "One did";
    $("pd-each").hidden = p.length < 2;
    $("pd-picture").replaceChildren();
    $("pd-done").textContent = "";
    if (open) show(open);
  }

  function show(a) {
    var day = $(a.getAttribute("href").slice(1)), box = $("pd-day-text"), p = picked();
    if (!day) return;
    if (open) open.removeAttribute("aria-current");
    open = a;
    a.setAttribute("aria-current", "true");
    var copy = [].slice.call(day.childNodes).map(function (n) { return n.cloneNode(true); });
    box.replaceChildren.apply(box, copy);
    var items = [].slice.call(box.querySelectorAll("li"));
    items.forEach(function (li) { if (p.indexOf(li.getAttribute("data-c")) < 0) li.remove(); });
    if (items.length && !box.querySelector("li")) {
      var none = document.createElement("p");
      none.textContent = "Nothing posted.";
      box.querySelector("ul").replaceWith(none);
    }
    $("pd-day").hidden = false;
  }

  // A day that was asked for takes the focus, so its links come next.
  function pick(a) { show(a); $("pd-day").focus({ preventScroll: true }); }

  function hide(quietly) {
    $("pd-day").hidden = true;
    if (open) { open.removeAttribute("aria-current"); if (!quietly) open.focus(); }
    open = null;
  }

  function link() {
    var p = picked();
    return location.origin + location.pathname + (p.length === all.length ? "" : "?show=" + p.join(","));
  }

  // The picture is one square a day, with what it counts written on it.
  function picture() {
    var c = document.createElement("canvas"), g = c.getContext("2d"), p = picked();
    if (!g) return null;
    c.width = 1200; c.height = 630;
    var colour = { both: "#9B2626", one: "#F2AB86", small: "#FBE6DB", quiet: "#E6ECEA" };
    g.fillStyle = "#FFFFFF"; g.fillRect(0, 0, 1200, 630);
    g.fillStyle = "#101C1F"; g.font = "500 50px Outfit, system-ui, sans-serif";
    var y = 104, line = "";
    sentence(now, p).split(" ").forEach(function (w) {
      if (g.measureText(line + w).width > 1080) { g.fillText(line, 60, y); y += 60; line = ""; }
      line += w + " ";
    });
    g.fillText(line, 60, y);
    var pad = (new Date(Date.UTC(+year, 0, 1)).getUTCDay() + 6) % 7, size = 17, step = 20.4;
    days.forEach(function (d, i) {
      var k = i + pad;
      g.fillStyle = colour[now.marks[i]];
      g.fillRect(60 + Math.floor(k / 7) * step, y + 54 + (k % 7) * step, size, size);
    });
    g.font = "22px 'DM Sans', system-ui, sans-serif";
    var x = 60, ky = y + 54 + 7 * step + 36;
    (p.length > 1 ? [["both", "both"], ["one", "one"]] : [["one", "a problem"]]).concat([["small", "small notice, not counted"], ["quiet", "nothing posted"]]).forEach(function (k) {
      g.fillStyle = colour[k[0]]; g.fillRect(x, ky - 16, 18, 18);
      g.fillStyle = "#52635F"; g.fillText(k[1], x + 27, ky);
      x += g.measureText(k[1]).width + 62;
    });
    g.fillStyle = "#52635F";
    g.fillText("From each company’s own status page, to " + through + ". Short and partial ones count, so it isn’t downtime.", 60, 540);
    g.fillText("Companies post in different ways, so this isn’t a ranking.", 60, 572);
    g.textAlign = "right"; g.font = "600 22px 'DM Sans', system-ui, sans-serif"; g.fillStyle = "#1B6350";
    g.fillText("opensi.health/problem-days", 1140, 572);
    return c;
  }

  root.addEventListener("click", function (e) {
    var a = e.target.closest(".pd-grid > a"), b = e.target.closest("[data-pd]");
    if (a && !e.metaKey && !e.ctrlKey && !e.shiftKey) { e.preventDefault(); pick(a); return; }
    if (!b) return;
    var done = $("pd-done");
    if (b.getAttribute("data-pd") === "close") hide(false);
    if (b.getAttribute("data-pd") === "copy") {
      var url = link(), said = function (ok) { done.textContent = ok ? "Copied." : url; };
      if (navigator.clipboard) navigator.clipboard.writeText(url).then(function () { said(true); }, function () { said(false); });
      else said(false);
    }
    if (b.getAttribute("data-pd") === "picture") {
      var c = picture();
      if (!c) { done.textContent = "This browser can’t make the picture."; return; }
      var img = new Image();
      img.alt = sentence(now, picked()); img.width = 1200; img.height = 630; img.src = c.toDataURL("image/png");
      var save = document.createElement("a");
      save.href = img.src; save.download = "problem-days-" + year + ".png"; save.className = "btn2"; save.textContent = "Save the picture";
      $("pd-picture").replaceChildren(img, save);
      done.textContent = "The picture is below.";
    }
  });
  document.addEventListener("keydown", function (e) { if (e.key === "Escape" && open) hide(false); });
  boxes.forEach(function (b) { b.addEventListener("change", draw); });

  var asked = (new URLSearchParams(location.search).get("show") || "").split(",").filter(function (c) { return all.indexOf(c) >= 0; });
  if (asked.length) boxes.forEach(function (b) { b.checked = asked.indexOf(b.value) >= 0; });
  $("pd-picks").hidden = false;
  $("pd-share").hidden = false;
  $("pd-months").hidden = false;
  month(cells[cells.length - 1].closest(".pd-month")); // the last one read
  draw();
})();
