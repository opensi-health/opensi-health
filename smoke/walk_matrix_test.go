package smoke

// The walk matrix: a page or a task is repeated at three widths, each with
// the light and the dark colour scheme. The whole matrix runs with
// SMOKE_WALK=1; without it one variant of the pages runs.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/cdproto/emulation"
)

type walkVVariant struct {
	width, height int64
	dark          bool
}

func (v walkVVariant) scheme() string {
	if v.dark {
		return "dark"
	}

	return "light"
}

func (v walkVVariant) tag() string { return fmt.Sprintf("%d-%s", v.width, v.scheme()) }

func walkVFull() bool { return os.Getenv("SMOKE_WALK") == "1" }

func walkVVariants() []walkVVariant {
	var out []walkVVariant

	for _, w := range [][2]int64{{390, 844}, {768, 1024}, {1280, 800}} {
		for _, dark := range []bool{false, true} {
			out = append(out, walkVVariant{w[0], w[1], dark})
		}
	}

	return out
}

// walkVOpen is a tab of the variant's size and colour scheme.
func walkVOpen(t *testing.T, v walkVVariant) *tab {
	t.Helper()

	p := open(t, func(c *tabConfig) { c.width, c.height, c.mobile = v.width, v.height, v.width < 500 })
	p.run("colour scheme "+v.scheme(), waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: v.scheme()}},
	}))

	return p
}

// --- what a program can see of a layout ----------------------------------------

// walkVAuditJS lists what looks wrong on the page: text cut off, controls on
// top of each other, text with little contrast against its background and
// (on a phone) controls smaller than 44px. Each line is "kind: detail". The
// lines are heuristics to be read beside the picture, not verdicts.
const walkVAuditJS = `JSON.stringify((function () {
	var out = [], vis = function (e) {
		if (!e.checkVisibility({checkOpacity: true, checkVisibilityCSS: true})) return false;
		var r = e.getBoundingClientRect();
		return r.width > 2 && r.height > 2 && r.right > 0 && r.left < document.documentElement.clientWidth;
	};
	var name = function (e) {
		var t = (e.innerText || e.getAttribute("aria-label") || e.getAttribute("name") || "").trim().replace(/\s+/g, " ").slice(0, 40);
		var c = typeof e.className === "string" ? e.className.split(" ").filter(Boolean).slice(0, 2).join(".") : "";
		return e.tagName.toLowerCase() + (e.id ? "#" + e.id : c ? "." + c : "") + " " + JSON.stringify(t);
	};
	var all = [].slice.call(document.querySelectorAll("body *"));

	all.forEach(function (e) {
		if (!vis(e) || !(e.innerText || "").trim() || e.clientWidth < 3) return;
		var s = getComputedStyle(e);
		var x = /hidden|clip/.test(s.overflowX) || s.textOverflow === "ellipsis", y = /hidden|clip/.test(s.overflowY);
		if (x && e.scrollWidth > e.clientWidth + 1) out.push("clipped: " + name(e) + " by " + (e.scrollWidth - e.clientWidth) + "px across");
		else if (y && e.scrollHeight > e.clientHeight + 4) out.push("clipped: " + name(e) + " by " + (e.scrollHeight - e.clientHeight) + "px down");
	});

	var controls = all.filter(function (e) {
		return e.matches("a[href],button,input:not([type=hidden]),select,textarea,summary") && vis(e) && !e.closest(".sr, [data-tip]");
	});
	var boxes = controls.map(function (e) { return [].slice.call(e.getClientRects()); });
	for (var i = 0; i < controls.length; i++) for (var j = i + 1; j < controls.length; j++) {
		var a = controls[i], b = controls[j];
		if (a.contains(b) || b.contains(a)) continue;
		// Meant to lie on top: the report button of a provider card, and the
		// open menu over the page.
		if (a.closest("[id^=report-card-]") || b.closest("[id^=report-card-]") || a.closest("details.mobile-nav") || b.closest("details.mobile-nav")) continue;
		var hit = boxes[i].some(function (p) { return boxes[j].some(function (q) {
			return Math.min(p.right, q.right) - Math.max(p.left, q.left) > 4 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 4; }); });
		if (hit) out.push("overlap: " + name(a) + " and " + name(b));
	}

	if (window.innerWidth < 500) controls.forEach(function (e) {
		var s = getComputedStyle(e), p = e.parentElement;
		// A link inside a sentence is as tall as its line.
		if (s.display === "inline" && p && p.textContent.trim().length > e.textContent.trim().length + 8) return;
		var target = e.matches("input[type=radio],input[type=checkbox]") && e.closest("label") || e;
		var r = target.getBoundingClientRect();
		if (r.height < 43.5 || r.width < 43.5) out.push("small target: " + name(e) + " " + Math.round(r.width) + "x" + Math.round(r.height));
	});

	var rgb = function (c) {
		var m = c.match(/[\d.]+/g);
		if (!m) return null;
		if (c.indexOf("color(srgb") === 0) return [m[0] * 255, m[1] * 255, m[2] * 255, m.length > 3 ? +m[3] : 1];
		if (c.indexOf("rgb") !== 0) return null;
		return [+m[0], +m[1], +m[2], m.length > 3 ? +m[3] : 1];
	};
	var over = function (top, under) { return [0, 1, 2].map(function (i) { return top[i] * top[3] + under[i] * (1 - top[3]); }).concat(1); };
	var lum = function (c) {
		var v = [0, 1, 2].map(function (i) { var x = c[i] / 255; return x <= 0.03928 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4); });
		return 0.2126 * v[0] + 0.7152 * v[1] + 0.0722 * v[2];
	};
	var seen = {};
	all.forEach(function (e) {
		if (![].some.call(e.childNodes, function (n) { return n.nodeType === 3 && n.textContent.trim().length > 1; })) return;
		if (!vis(e) || e.closest(".sr, [disabled], [aria-hidden=true]") || e instanceof SVGElement) return;
		// The sign-in pages' logo lies over the dark panel beside it on a narrow
		// screen. The panel paints what is behind it, not an element around it, so
		// there it is measured against the panel's colour. A panel that is a
		// picture is like any painted picture: not measured here.
		var mark = e.closest(".auth > .brand"), night = mark && document.querySelector(".auth > .night"), on = false;
		if (night) {
			var a = e.getBoundingClientRect(), b = night.getBoundingClientRect();
			on = a.left >= b.left && a.right <= b.right && a.top >= b.top && a.bottom <= b.bottom;
		}
		var s = getComputedStyle(e), layers = [], n = e;
		for (; n; n = on && n === mark ? night : n.parentElement) {
			var ns = getComputedStyle(n);
			if (ns.backgroundImage !== "none") return;
			var bg = rgb(ns.backgroundColor);
			if (bg && bg[3] > 0) { layers.push(bg); if (bg[3] === 1) break; }
		}
		var back = getComputedStyle(document.documentElement).colorScheme === "dark" ? [18, 18, 18, 1] : [255, 255, 255, 1];
		for (var k = layers.length - 1; k >= 0; k--) back = over(layers[k], back);
		var fg = rgb(s.color);
		if (!fg) return;
		var l1 = lum(over(fg, back)), l2 = lum(back), ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
		var size = parseFloat(s.fontSize), large = size >= 24 || (size >= 18.66 && +s.fontWeight >= 700);
		var key = s.color + " on " + back.slice(0, 3).map(Math.round).join(",");
		if (ratio < (large ? 3 : 4.5) - 0.05 && !seen[key]) { seen[key] = 1; out.push("contrast: " + name(e) + " " + ratio.toFixed(2) + ":1 (" + key + ", " + size + "px)"); }
	});

	return out;
})())`

var walkVFound = struct {
	sync.Mutex
	at map[string]map[string]bool // "page: finding" -> variants
}{at: map[string]map[string]bool{}}

// walkVReported keeps one failure for one defect: the other variants that
// meet it only log it.
var walkVReported sync.Map

func walkVBug(t *testing.T, defect, format string, args ...any) {
	t.Helper()

	if _, seen := walkVReported.LoadOrStore(defect, true); seen {
		t.Logf("seen again (%s): %s", defect, fmt.Sprintf(format, args...))
		return
	}

	failf(t, "PRODUCT BUG: "+format, args...)
}

// walkVNotCovered says what the walk could not reach, in the log and in
// walk-findings.txt.
func walkVNotCovered(t *testing.T, what string) {
	t.Helper()
	t.Logf("NOT COVERED: %s", what)

	walkVFound.Lock()
	defer walkVFound.Unlock()

	if walkVFound.at["NOT COVERED: "+what] == nil {
		walkVFound.at["NOT COVERED: "+what] = map[string]bool{}
	}
}

// walkVLook checks the page as it stands and takes its full picture. Sideways
// scrolling and hard-to-read text fail the test; everything the audit lists
// is written to walk-findings.txt beside the pictures.
func walkVLook(t *testing.T, p *tab, v walkVVariant, step string) {
	t.Helper()

	// A pointer left resting where the last click was opens whatever tooltip
	// is under it now: what is looked at is the page, not that.
	p.mouseTo("move the pointer away", 0, 0)

	if over := p.overflow(); over > 0 {
		walkVBug(t, "scroll "+step, "%s at %s: the page scrolls sideways by %vpx", step, v.tag(), over)
	}

	var lines []string
	if err := json.Unmarshal([]byte(p.str(walkVAuditJS)), &lines); err != nil {
		failf(t, "%s at %s: the layout audit did not run: %v", step, v.tag(), err)
	}

	var faint []string

	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "contrast: "); ok {
			faint = append(faint, rest)
		}
	}

	if len(faint) > 0 {
		walkVBug(t, "contrast "+step, "%s at %s: text that can barely be read: %s", step, v.tag(), strings.Join(faint, "; "))
	}

	walkVFound.Lock()
	for _, l := range lines {
		k := step + " | " + l
		if walkVFound.at[k] == nil {
			walkVFound.at[k] = map[string]bool{}
		}

		walkVFound.at[k][v.tag()] = true
	}
	walkVFound.Unlock()

	p.page(step + " " + v.tag())
}

// walkVWrite writes what the audits found so far.
func walkVWrite(t *testing.T) {
	walkVFound.Lock()
	defer walkVFound.Unlock()

	var out []string

	for k, vs := range walkVFound.at {
		var at []string
		for v := range vs {
			at = append(at, v)
		}

		sort.Strings(at)

		if len(at) > 0 {
			k += " [" + strings.Join(at, " ") + "]"
		}

		out = append(out, k)
	}

	sort.Strings(out)

	shots.Lock()
	dir := shotDir()
	shots.Unlock()

	if err := os.WriteFile(filepath.Join(dir, "walk-findings.txt"), []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		t.Logf("walk findings not written: %v", err)
	}

	t.Logf("%d layout findings, listed in %s", len(out), filepath.Join(dir, "walk-findings.txt"))
}
