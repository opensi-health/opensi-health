// What an error message likely means. The rules are in the page's own list;
// this matches the pasted text against them, here in the browser. It makes no
// request and keeps nothing (docs/INVARIANTS.md, I121).
(function () {
  "use strict";
  var box = document.getElementById("dm-box");
  if (!box) return;

  var $ = function (id) { return document.getElementById(id); };
  var text = $("dm-text"), answer = $("dm-answer"), took = $("dm-took");
  var choice = $("dm-company");
  var at = function (el, name) { return el.getAttribute(name) || ""; };
  var fits = function (pattern, message) { return pattern !== "" && new RegExp(pattern, "im").test(message); };
  var companies = [].slice.call(choice.options).filter(function (o) { return at(o, "data-names"); }).map(function (o) {
    return { id: o.value, name: o.textContent, names: at(o, "data-names"), down: at(o, "data-down") };
  });
  var rules = [].slice.call(document.querySelectorAll("#dm-list li")).map(function (li) {
    return { li: li, order: +at(li, "data-order"), company: at(li, "data-company"), match: at(li, "data-match"), code: at(li, "data-code"), sure: at(li, "data-sure") !== "" };
  }).sort(function (a, b) { return a.order - b.order; });

  // The three below are From, Covered and Judge of internal/errorwords.
  function from(message) {
    if (fits(at(box, "data-others"), message)) return "other";
    var found = companies.filter(function (c) { return fits(c.names, message); });
    return found.length === 1 ? found[0].id : "";
  }

  function covered(message, company) {
    return (company !== "" && company !== "other") || !fits(at(box, "data-notyet"), message);
  }

  function judge(message, company) {
    if (!covered(message, company)) return null;
    company = company || from(message);
    for (var i = 0; i < rules.length; i++) {
      var r = rules[i], known = r.company === "" || r.company === company;
      if (((known || (company === "" && r.sure)) && fits(r.match, message)) || (known && fits(r.code, message))) return r;
    }
    return null;
  }

  var KEYS = /\b(?:sk[-][\w-]{12,}|AIza[\w-]{20,}|xai[-][\w-]{20,}|gsk_\w{20,}|AKIA[A-Z0-9]{12,}|gh[pousr]_\w{20,}|github_pat_\w{20,}|eyJ[\w-]{10,}\.[\w-]{10,}(?:\.[\w-]*)?)|\bBearer\s+[\w.~+\/-]{16,}=*/g;

  function clean() {
    var out = text.value.replace(KEYS, "[key removed]");
    if (out === text.value) return;
    text.value = out;
    took.hidden = false;
  }

  function make(tag, words, name) {
    var el = document.createElement(tag);
    el.textContent = words;
    if (name) el.className = name;
    return el;
  }

  function link(href, words) {
    var p = make("p", ""), a = make("a", words, "go");
    a.href = href;
    p.append(a);
    return p;
  }

  function read() {
    clean();
    var message = text.value.trim();
    var picked = choice.value;
    if (!message) { answer.replaceChildren(make("p", "Paste a message first.")); return; }

    var company = picked || from(message), r = judge(message, picked);
    var id = (r && r.company) || company;
    var known = companies.filter(function (c) { return c.id === id; })[0];
    var out = [];

    if (r) {
      out.push(make("h2", r.li.querySelector("[data-said]").textContent));
      [].slice.call(r.li.querySelector(".dm-means").children).forEach(function (el) { out.push(el.cloneNode(true)); });
      if (company === "other") out.push(make("p", "We don’t have this company’s own words yet."));
      else if (!known) out.push(make("p", "Choose the company above, and the answer can be closer."));
    } else if (!covered(message, picked)) {
      known = null;
      out.push(make("h2", "We don’t cover Gemini yet"));
      out.push(make("p", "This may be a Gemini error. We can’t say yet whether it’s them or you. Google’s own words for its error codes are on our Gemini page."));
      out.push(link("/errors/gemini-api", "What Gemini API error codes mean →"));
    } else {
      out.push(make("h2", "We don’t know this message"));
      out.push(make("p", "We’d rather say so than guess. Look at whether the service is down now, then at the company’s own error page."));
    }

    out.push(known ? link(known.down, "Is " + known.name + " down now? →") : link("/", "See what’s down now →"));
    answer.replaceChildren.apply(answer, out);
    if (answer.scrollIntoView) answer.scrollIntoView({ block: "nearest" }); // a phone shows the box and no more
  }

  // Neither the box nor the list has a name, so nothing here can be sent.
  choice.addEventListener("change", function () { if (text.value.trim()) read(); });
  $("dm-go").addEventListener("click", read);
  text.addEventListener("paste", function () { setTimeout(read, 0); });
  text.addEventListener("input", function () { took.hidden = true; clean(); });
  box.hidden = false;
})();
