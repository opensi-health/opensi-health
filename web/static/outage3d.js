/* OpenSI Health: the 3D outage view. Our own code, no library, no request.
 *
 * It reads what the page already says: [data-node] is a service, [data-link]
 * is one proven link, [data-replay] is a past outage. Nothing is stored here,
 * so the picture and the list can't disagree. When the page's live refresh
 * brings newer lists, they are mounted in place of the old ones.
 *
 * Part 1 draws (a camera, four floors, a 2D canvas). Part 2 wires the page.
 */
(function (root) {
  'use strict';

  /* ---------- 1. the picture ---------- */

  var R = 340;         // radius of a floor
  var H = 222;         // height between floors
  var D = 2300;        // how far the eye stands
  var N = 26;          // points along a link
  var TAU = Math.PI * 2;
  var BAD = { degraded: 1, 'partial-outage': 1, 'major-outage': 1 };

  function clamp(v, a, b) { return v < a ? a : v > b ? b : v; }
  function rgb(h) { h = h.replace('#', ''); return [0, 2, 4].map(function (i) { return parseInt(h.substr(i, 2), 16); }); }
  function mix(a, b, t) { a = rgb(a); b = rgb(b); return '#' + a.map(function (v, i) { return ('0' + Math.round(v + (b[i] - v) * t).toString(16)).slice(-2); }).join(''); }
  function alpha(h, a) { return 'rgba(' + rgb(h).join(',') + ',' + a + ')'; }
  function ease(t) { return t < 0 ? 0 : t > 1 ? 1 : 1 - Math.pow(1 - t, 3); }

  /* Where each service stands. A floor is a sunflower of evenly spaced places:
   * the most used services take the middle, the rest take the free place
   * nearest to what they use, so links stay short. Same data, same picture. */
  function layout(nodes, links) {
    var by = Object.create(null), floors = [[], [], [], []];
    nodes.forEach(function (n) { by[n.id] = n; n.up = []; n.down = []; n.link = []; floors[n.floor].push(n); });
    links = links.filter(function (l) { return by[l.from] && by[l.to]; });
    links.forEach(function (l) {
      l.a = by[l.to]; l.b = by[l.from];          // a is what is used (never on a higher floor), b who uses it
      l.a.up.push(l.b); l.b.down.push(l.a); l.a.link.push(l); l.b.link.push(l);
    });
    floors.forEach(function (list, f) {
      var n = list.length, free = [], big = n > 70 ? Math.sqrt(70 / n) : 1;
      for (var i = 0; i < n; i++) {
        var r = R * 0.91 * (i ? Math.sqrt((i + 1.4) / (n + 0.9)) : 0.13), a = i * 2.399963 + f * 0.9;
        free.push([r * Math.cos(a), r * Math.sin(a)]);
      }
      list.sort(function (p, q) { return q.up.length - p.up.length || q.link.length - p.link.length || (p.id < q.id ? -1 : 1); });
      list.forEach(function (s, i) {
        var tx = 0, tz = 0, k = 0, best = 0, bd = 1e9;
        s.down.forEach(function (u) { if (u.floor < f || (u.floor === f && u.x !== undefined)) { tx += u.x; tz += u.z; k++; } });
        if (k) {
          // stand just outside what you use: that keeps a crowd around one cloud apart
          tx /= k; tz /= k;
          free.forEach(function (p, j) { var d = (p[0] - tx) * (p[0] - tx) + (p[1] - tz) * (p[1] - tz); if (d < bd) { bd = d; best = j; } });
        }
        var p = free.splice(best, 1)[0];
        s.x = p[0]; s.z = p[1]; s.y = f * H;
        s.r = clamp(5.6 + 2.3 * Math.sqrt(s.up.length), 5.6, 16) * Math.max(big, 0.5);
        s.rank = s.up.length * 4 + s.link.length + (4 - f) * 0.1;
        s.e = 1; s.lift = 0; s.la = 0; s.slot = -1; s.i = i;
      });
    });
    links.forEach(function (l, i) {
      var a = l.a, b = l.b, dy = b.y - a.y, dx = b.x - a.x, dz = b.z - a.z, same = a.floor === b.floor;
      var h = 34 + Math.sqrt(dx * dx + dz * dz) * 0.2, y0 = a.y + a.r * 2.1 + 6, y1 = b.y + (same ? b.r * 2 + 5 : 0);
      var c1 = same ? [a.x + dx * 0.12, y0 + h, a.z + dz * 0.12] : [a.x + dx * 0.02, y0 + dy * 0.58, a.z + dz * 0.02];
      var c2 = same ? [b.x - dx * 0.12, y1 + h, b.z - dz * 0.12] : [b.x, y1 - dy * 0.5, b.z];
      l.p = [];
      for (var s = 0; s <= N; s++) {
        var t = s / N, u = 1 - t, q0 = u * u * u, q1 = 3 * u * u * t, q2 = 3 * u * t * t, q3 = t * t * t;
        l.p.push([a.x * q0 + c1[0] * q1 + c2[0] * q2 + b.x * q3, y0 * q0 + c1[1] * q1 + c2[1] * q2 + y1 * q3, a.z * q0 + c1[2] * q1 + c2[2] * q2 + b.z * q3]);
      }
      l.same = same; l.low = Math.min(a.floor, b.floor); l.i = i; l.g = 0; l.on = 0; l.s = [];
    });
    return { nodes: nodes, links: links, by: by, floors: floors };
  }

  function Scene(world, theme, makeCanvas) {
    this.w = world; this.theme = theme; this.make = makeCanvas; this.sprites = {};
    this.cam = { yaw: -0.5, pitch: 0.31, zoom: 1, px: 0, py: 0, top: 0 };
    this.to = { yaw: -0.5, pitch: 0.31, zoom: 1, px: 0, py: 0, top: 0 };
    this.focus = null; this.hover = null; this.hot = null; this.names = FLOORS; this.subs = ['', '', '', ''];
    this.heads = []; this.lights = [];          // what the last frame drew of the direction
    this.claims = null; this.states = null;     // a past outage puts its own here
    this.rise = 1; this.time = 0; this.flow = false; this.fast = false;
  }
  var P = Scene.prototype;

  P.setTheme = function (t) { this.theme = t; this.sprites = {}; };
  /* Beside a chosen service no other shows its own status, unless one of the
     two names the other as the cause: down at once is not related (I78). */
  P.stateOf = function (n) {
    if (this.states) return this.states[n.id] || 'past';
    return !this.focus || n === this.focus || n.link.some(function (l) { return l.nm; }) ? n.state : 'past';
  };
  P.claimOf = function (l) { return this.claims ? this.claims[l.from + '>' + l.to] || 'uses' : l.claim; };
  P.colorOf = function (st) {
    var t = this.theme;
    return st === 'operational' ? t.ok : st === 'degraded' ? t.warn : st === 'partial-outage' ? t.part : st === 'major-outage' ? t.bad : t.none;
  };

  /* Which services and links the choice lights up. */
  P.pick = function (id) {
    var w = this.w, me = this, lit = {}, f = id && w.by[id];
    w.links.forEach(function (l) {
      var c = me.claimOf(l);
      l.want = f ? (l.a === f || l.b === f) : me.claims ? c !== 'uses' : false;
      var nm = l.want && c === 'named'; if (!l.want || nm && !l.nm) l.g = 0; l.nm = nm; // a named cause draws its line afresh, in red
      if (l.want) { lit[l.from] = 1; lit[l.to] = 1; }
    });
    if (this.states) Object.keys(this.states).forEach(function (k) { lit[k] = 1; });
    if (f) lit[id] = 1;
    this.focus = f || null;
    this.some = !!(f || this.claims);
    w.nodes.forEach(function (n) { n.lit = !!lit[n.id]; n.slot = -1; n.blamed = n.up.length && n.link.some(function (l) { return l.nm && l.a === n; }); });
    var born = this.time;
    w.links.forEach(function (l) { if (l.want && !l.g) l.t0 = born + (l.low * 0.12) + (l.i % 7) * 0.045; });
  };

  P.settle = function () {
    var me = this; this.rise = 1;
    ['yaw', 'pitch', 'zoom', 'px', 'py', 'top'].forEach(function (k) { me.cam[k] = me.to[k]; });
    this.w.links.forEach(function (l) { l.g = l.want ? 1 : 0; l.on = l.g; });
    this.w.nodes.forEach(function (n) { n.e = me.some && !n.lit ? 0 : 1; n.lift = me.some && n.lit ? 1 : 0; n.la = 9; });
    this.snap = true;
  };

  /* One step in time. Answers whether anything is still on its way. */
  P.step = function (dt) {
    var me = this, busy = false, k = 1 - Math.exp(-dt * 7);
    this.time += dt;
    ['yaw', 'pitch', 'zoom', 'px', 'py', 'top'].forEach(function (c) {
      var d = me.to[c] - me.cam[c];
      if (Math.abs(d) > 0.0004) { me.cam[c] += d * k; busy = true; } else me.cam[c] = me.to[c];
    });
    if (this.rise < 1) { this.rise = Math.min(1, this.rise + dt / 1.5); busy = true; }
    this.w.nodes.forEach(function (n) {
      var e = me.some && !n.lit ? 0 : 1, l = me.some && n.lit ? 1 : 0;
      if (Math.abs(e - n.e) > 0.004) { n.e += (e - n.e) * k; busy = true; } else n.e = e;
      if (Math.abs(l - n.lift) > 0.004) { n.lift += (l - n.lift) * k; busy = true; } else n.lift = l;
    });
    this.w.links.forEach(function (l) {
      if (l.want && l.g < 1) { l.g = clamp((me.time - l.t0) / 0.75, 0.0001, 1); busy = true; }
      var on = l.want ? 1 : 0;
      if (Math.abs(on - l.on) > 0.01) { l.on += (on - l.on) * k; busy = true; } else l.on = on;
    });
    this.snap = false;
    return busy;
  };

  P.fit = function (w, h) {
    // Room for the floor names at the left when there is width for them.
    this.vw = w; this.vh = h; this.wide = w >= 620;
    var side = this.wide ? 150 : 14, sp = Math.sin(0.31), cp = Math.cos(0.31);
    var top = Math.max(this.wide ? 30 : 34, this.cam.top), bottom = this.foot || (this.wide ? 62 : 26);
    var s = Math.min((w - side - (this.wide ? 26 : 14)) / (2 * R), (h - top - bottom) / (3 * H * cp + 2 * R * sp + 24));
    this.scale = s; this.cx = side + (w - side - (this.wide ? 26 : 14)) / 2; this.cy = top + (h - top - bottom) / 2 - 6;
  };

  P.aim = function () {
    var c = this.cam;
    this.m = [Math.cos(c.yaw), Math.sin(c.yaw), Math.cos(c.pitch), Math.sin(c.pitch), this.scale * c.zoom, this.cx + c.px, this.cy + c.py];
  };
  // [x, y, size, depth]
  P.at = function (x, y, z) {
    var m = this.m, X = x * m[0] + z * m[1], Z = -x * m[1] + z * m[0];
    y -= H * 1.5;
    var Y = y * m[2] - Z * m[3], d = y * m[3] + Z * m[2], k = D / (D - d) * m[4];
    return [m[5] + X * k, m[6] - Y * k, k, d];
  };

  // The floors come up one after another, from the bottom, when the view opens.
  P.up = function (f) { return ease((this.rise - f * 0.18) / 0.46); };

  P.sprite = function (color, kind) {
    var key = color + kind, s = this.sprites[key];
    if (s) return s;
    var t = this.theme, n = 128, c = this.make(n, n), g = c.getContext('2d'), q;
    if (kind === 'ball') {
      q = g.createRadialGradient(48, 40, 4, 62, 60, 60);
      q.addColorStop(0, mix(color, '#ffffff', t.light ? 0.62 : 0.72));
      q.addColorStop(0.28, mix(color, '#ffffff', t.light ? 0.16 : 0.2));
      q.addColorStop(0.68, mix(color, t.deep, t.light ? 0.1 : 0.3));
      q.addColorStop(1, mix(color, t.deep, t.light ? 0.38 : 0.72));
      g.fillStyle = q; g.beginPath(); g.arc(64, 64, 58, 0, TAU); g.fill();
      // light coming back off the floor
      q = g.createRadialGradient(72, 118, 2, 72, 112, 44);
      q.addColorStop(0, alpha(mix(color, '#ffffff', 0.45), 0.55)); q.addColorStop(1, alpha(color, 0));
      g.save(); g.beginPath(); g.arc(64, 64, 58, 0, TAU); g.clip(); g.fillStyle = q; g.fillRect(0, 0, n, n); g.restore();
      q = g.createRadialGradient(46, 34, 1, 46, 34, 17);
      q.addColorStop(0, 'rgba(255,255,255,.95)'); q.addColorStop(1, 'rgba(255,255,255,0)');
      g.fillStyle = q; g.fillRect(0, 0, n, n);
    } else {
      q = g.createRadialGradient(64, 64, 2, 64, 64, 64);
      q.addColorStop(0, alpha(color, 0.75)); q.addColorStop(0.35, alpha(color, 0.28)); q.addColorStop(1, alpha(color, 0));
      g.fillStyle = q; g.fillRect(0, 0, n, n);
    }
    return (this.sprites[key] = c);
  };

  P.ring = function (g, y, r) {
    g.beginPath();
    for (var i = 0; i <= 64; i++) { var a = i / 64 * TAU, p = this.at(Math.cos(a) * r, y, Math.sin(a) * r); if (i) g.lineTo(p[0], p[1]); else g.moveTo(p[0], p[1]); }
    g.closePath();
  };

  P.floor = function (g, f) {
    var t = this.theme, u = this.up(f), tint = t.tint[f]; if (!u) return;
    var y = f * H - (1 - u) * 60, b = this.at(0, y, 0), k = this.cam, i, a, p, q;
    g.globalAlpha = u;
    // the slab's side, then its top
    this.ring(g, y - 11, R); g.fillStyle = t.slab; g.fill();
    this.ring(g, y, R);
    var ry = R * this.m[4] * Math.max(Math.sin(k.pitch), 0.05);
    q = g.createLinearGradient(0, b[1] - ry, 0, b[1] + ry);
    q.addColorStop(0, alpha(t.light ? '#ffffff' : tint, t.top[0])); q.addColorStop(0.55, alpha(t.light ? mix('#ffffff', tint, 0.1) : tint, t.top[1])); q.addColorStop(1, alpha(t.light ? mix('#ffffff', tint, 0.2) : tint, t.top[2]));
    g.fillStyle = q; g.fill();
    // a pool of light in the middle
    if (!this.fast) { g.save(); g.clip(); g.globalAlpha = u * t.pool; var pw = R * 2.1 * this.m[4]; g.drawImage(this.sprite(tint, 'glow'), b[0] - pw / 2, b[1] - pw * Math.sin(k.pitch) / 2, pw, pw * Math.sin(k.pitch)); g.restore(); g.globalAlpha = u; this.ring(g, y, R); }
    q = g.createLinearGradient(0, b[1] - ry, 0, b[1] + ry);
    q.addColorStop(0, alpha(tint, 0.22)); q.addColorStop(1, alpha(tint, 0.95));
    g.strokeStyle = q; g.lineWidth = 1.4; g.stroke();
    g.strokeStyle = alpha(tint, 0.13); g.lineWidth = 1;
    this.ring(g, y, R * 0.68); g.stroke(); this.ring(g, y, R * 0.36); g.stroke();
    // marks on the rim, so a turn shows
    g.strokeStyle = alpha(tint, 0.42); g.beginPath();
    for (i = 0; i < 72; i++) {
      a = i / 72 * TAU; q = i % 6 ? 0.975 : 0.945;
      p = this.at(Math.cos(a) * R * q, y, Math.sin(a) * R * q); g.moveTo(p[0], p[1]);
      p = this.at(Math.cos(a) * R * 0.99, y, Math.sin(a) * R * 0.99); g.lineTo(p[0], p[1]);
    }
    g.stroke(); g.globalAlpha = 1;
  };

  /* The part of every link between floor f and the next one. */
  P.lines = function (g, f, top) {
    var me = this, t = this.theme, w = this.w, u = Math.min(this.up(f), this.up(Math.min(f + 1, 3)));
    if (!u) return;
    var z = this.m[4];
    function run(l, from, to) {
      var open = false, last = N * to, s = Math.floor(N * from), p, gap;
      for (; s <= last; s++) {
        gap = l.same ? l.low : clamp(Math.floor((l.p[s][1] - 0.01) / H), 0, 3);
        if (!top && gap !== f) { if (open && gap > f) { p = l.s[s]; g.lineTo(p[0], p[1]); break; } continue; }
        p = l.s[s]; if (open) g.lineTo(p[0], p[1]); else { g.moveTo(p[0], p[1]); open = true; }
      }
    }
    // everything else, as one faint veil
    var veil = this.some || top ? 0 : clamp(9 / Math.sqrt(w.links.length), 0.12, 1);
    if (veil) {
      g.beginPath(); w.links.forEach(function (l) { run(l, 0, 1); });
      g.strokeStyle = t.line; g.lineWidth = 1; g.globalAlpha = t.veil * veil * u; g.stroke();
    }
    var hov = !this.some && this.hover;
    w.links.forEach(function (l) {
      var near = hov && (l.a === hov || l.b === hov), hot = me.hot === l;
      if (!(l.on > 0.01 && l.g) && !near) return;
      var named = me.claimOf(l) === 'named'; if (named !== !!top) return;
      var c = named ? t.bad : hot ? t.hot : t.line, a = near ? 0.75 : l.on * (me.hot && !hot ? 0.45 : 1), wd = (named ? 2.6 : l.whole ? 2.1 : 1.7) * clamp(z, 0.75, 1.5);
      g.beginPath(); run(l, near ? 0 : 1 - l.g, 1); // it grows from the user to what it uses
      g.setLineDash([]); g.lineCap = 'round';
      if (!me.fast) { g.strokeStyle = c; g.globalAlpha = a * (named ? 0.26 : hot ? 0.3 : t.glow) * u; g.lineWidth = wd * (named ? 5 : 4); g.stroke(); }
      if (!l.whole) { g.setLineDash([wd * 2.6, wd * 2.7]); g.lineCap = 'butt'; }
      g.globalAlpha = a * (named || hot ? 1 : 0.85) * u; g.strokeStyle = c; g.lineWidth = hot ? wd * 1.35 : wd; g.stroke(); g.setLineDash([]);
    });
    g.globalAlpha = 1;
    // small lights that travel the arrow's way, from the user to what it uses
    if (this.flow && this.rise === 1 && !top) {
      var many = Math.max(1, Math.round(w.links.length / 14));
      w.links.forEach(function (l) {
        var lit = l.on > 0.5 && l.g === 1;
        if (!lit && (me.some || (l.i * 7) % many)) return;
        var ph = (me.time * (l.same ? 0.2 : 0.17) + l.i * 0.618) % 1.5; if (ph >= 1) return;
        var x = (1 - ph) * N, s = Math.floor(x), p = l.s[s], q = l.s[Math.min(s + 1, N)], r = x - s;
        if ((l.same ? l.low : clamp(Math.floor((l.p[s][1] - 0.01) / H), 0, 2)) !== f) return;
        var named = me.claimOf(l) === 'named', c = me.sprite(named ? t.bad : t.hot, 'glow'), d = (named ? 17 : lit ? 12 : 9) * z;
        g.globalAlpha = Math.sin(ph * Math.PI) * (lit ? 1 : 0.6) * u;
        var lx = p[0] + (q[0] - p[0]) * r, ly = p[1] + (q[1] - p[1]) * r;
        g.drawImage(c, lx - d / 2, ly - d / 2, d, d);
        me.lights.push({ l: l, x: lx, y: ly });
      });
      g.globalAlpha = 1;
    }
  };

  /* An arrowhead on a line, at the end that is used, just outside its ball:
     it points from a service to what it uses. Lit lines have a clear one; with
     nothing picked every line has a small faint one. */
  P.arrows = function (g) {
    var me = this, t = this.theme, hov = !this.some && this.hover, z = clamp(this.m[4], 0.8, 1.35);
    this.w.nodes.forEach(function (n) { n.aimed = false; });
    this.w.links.forEach(function (l) {
      var near = hov && (l.a === hov || l.b === hov), lit = near || l.want && l.g >= 1, faint = !lit && !me.some && me.rise === 1;
      if (!lit && !faint) return;
      var a = l.a, u = me.up(l.b.floor), named = me.claimOf(l) === 'named', len = (faint ? 7 : named ? 14 : 12) * z, out = a.sr + 1.5, i = 0, p, q;
      if (!u || a.sx === undefined) return;
      function far(p) { return Math.hypot(p[0] - a.sx, p[1] - a.sy); }
      // where the line leaves the ball it points at
      while (i < N && far(l.s[i]) < out) i++;
      p = l.s[i];
      if (i) { q = l.s[i - 1]; var k = clamp((out - far(q)) / (far(p) - far(q) || 1), 0, 1); p = [q[0] + (p[0] - q[0]) * k, q[1] + (p[1] - q[1]) * k]; }
      // and the way it runs there
      while (i < N && Math.hypot(l.s[i][0] - p[0], l.s[i][1] - p[1]) < len) i++;
      var dx = p[0] - l.s[i][0], dy = p[1] - l.s[i][1], d = Math.hypot(dx, dy); if (!d) return;
      // Seen end-on, the way a line runs can lead away from the ball: then
      // the head points at the ball itself.
      var ox = a.sx - p[0], oy = a.sy - p[1], o = Math.hypot(ox, oy) || 1;
      if ((dx * ox + dy * oy) / (d * o) < 0.3) { dx = ox; dy = oy; d = o; }
      dx /= d; dy /= d;
      var bx = p[0] - dx * len, by = p[1] - dy * len, wd = len * 0.52;
      g.beginPath(); g.moveTo(p[0], p[1]); g.lineTo(bx - dy * wd, by + dx * wd); g.lineTo(bx + dx * len * 0.22, by + dy * len * 0.22); g.lineTo(bx + dy * wd, by - dx * wd); g.closePath();
      g.globalAlpha = (faint ? 0.5 : me.hot && me.hot !== l ? 0.55 : 1) * u; g.lineJoin = 'round';
      if (!faint) { g.strokeStyle = t.halo; g.lineWidth = 3; g.stroke(); a.aimed = true; }
      g.fillStyle = named ? t.bad : faint ? t.line : t.hot; g.fill();
      me.heads.push({ l: l, x: p[0], y: p[1], dx: dx, dy: dy, len: len, faint: faint });
    });
    g.globalAlpha = 1;
  };

  P.dots = function (g, f, only) {
    var me = this, t = this.theme, u = this.up(f), sink = (1 - u) * 60, tilt = Math.max(this.m[3], 0.12);
    if (!u) return;
    (only ? [only] : this.w.floors[f]).map(function (n) { n.q = me.at(n.x, n.y - sink, n.z); return n; })
      .sort(function (a, b) { return a.q[3] - b.q[3]; }).forEach(function (n) {
        var q = n.q, me1 = n === me.focus, st = me.stateOf(n), bad = BAD[st] || n.blamed, big = me1 ? 1.35 : 1, k = q[2];
        var r = n.r * k * big * (0.62 + 0.38 * n.e), y = q[1] - r * 0.92 - n.lift * 7 * k, col = me.colorOf(st), halo = n.blamed ? t.bad : col;
        var far = 0.74 + 0.26 * (n.z * me.m[0] - n.x * me.m[1] + R) / (2 * R), vis = (t.dim + (1 - t.dim) * n.e) * u;
        n.sx = q[0]; n.sy = y; n.sr = r;
        // its shadow, and its light on the floor
        g.globalAlpha = vis * (t.light ? 0.22 : 0.5); g.fillStyle = t.shade; g.beginPath(); g.ellipse(q[0], q[1] + 1, r * 1.15, r * 1.15 * tilt + 1, 0, 0, TAU); g.fill();
        if (!me.fast && n.e > 0.3) { var w = r * (n.blamed ? 11 : bad || me1 ? 7.5 : 4.6); g.globalAlpha = vis * (n.blamed ? 1 : bad || me1 ? 0.6 : t.light ? 0.2 : 0.34); g.drawImage(me.sprite(halo, 'glow'), q[0] - w / 2, q[1] - w * tilt / 2, w, w * tilt); }
        if (bad && n.e > 0.3 || me1) {
          // trouble has a ring as well as a colour
          g.globalAlpha = vis * 0.9; g.strokeStyle = bad ? halo : t.hot; g.lineWidth = n.blamed ? 2.5 : 1.5;
          g.beginPath(); g.ellipse(q[0], q[1] + 1, r * 1.95, r * 1.95 * tilt, 0, 0, TAU); g.stroke();
          if (me.flow && !me.fast) {
            var b = (me.time * 0.32 + n.i * 0.3) % 1; g.globalAlpha = vis * 0.55 * (1 - b);
            g.beginPath(); g.ellipse(q[0], q[1] + 1, r * (1.95 + b * 2.6), r * (1.95 + b * 2.6) * tilt, 0, 0, TAU); g.stroke();
          }
        }
        if (!me.fast && n.e > 0.3) { g.save(); g.globalAlpha = vis * t.mirror; g.translate(q[0], q[1] + n.lift * 5 * k + r * 0.2); g.scale(1, -1); g.drawImage(me.sprite(col, 'ball'), -r * 1.1, -r * 2, r * 2.2, r * 2.2); g.restore(); }
        g.globalAlpha = vis * (n.e > 0.5 ? Math.max(far, 0.9) : far);
        g.drawImage(me.sprite(col, 'ball'), q[0] - r * 1.1, y - r * 1.1, r * 2.2, r * 2.2);
        if (n === me.hover) { g.globalAlpha = 1; g.strokeStyle = t.hot; g.lineWidth = 2; g.beginPath(); g.arc(q[0], y, r + 4, 0, TAU); g.stroke(); }
        g.globalAlpha = 1;
      });
  };

  /* Names. Each takes the first free place around its dot, the important ones
   * first. A name that has a place keeps it while it can, so nothing jumps. */
  P.labels = function (g) {
    var me = this, t = this.theme, taken = [], w = this.vw, h = this.vh, z = clamp(this.m[4] / 0.9, 0.9, 1.15), small = !this.wide;
    var kid = {}, tags = {};
    if (this.focus || this.claims) this.w.links.forEach(function (l) {
      if (!l.want) return; var c = me.claimOf(l);
      if (c === 'named') { kid[l.from] = (me.claims ? 'said ' : 'says ') + l.a.name + ' caused it'; tags[l.from] = 1; if (!tags[l.to]) kid[l.to] = 'named as the cause'; }
      if (c === 'named') for (var i = 4; i < N - 3; i += 2) taken.push([l.s[i][0] - 6, l.s[i][1] - 6, l.s[i][0] + 6, l.s[i][1] + 6, null]);
    });
    var many = this.w.links.length / 14; // only the ones a lot stands on say so
    if (!this.some && !small) this.w.nodes.forEach(function (n) { if (!n.floor && n.up.length > Math.max(5, many)) kid[n.id] = n.up.length + ' ' + verb(users(n)) + ' it'; });
    (this.keep || []).concat(this.tb || []).forEach(function (k) { taken.push([k[0], k[1], k[2], k[3], null]); });
    // no name lies over an arrowhead
    this.heads.forEach(function (a) { if (a.faint) return; var cx = a.x - a.dx * a.len / 2, cy = a.y - a.dy * a.len / 2, r = a.len * 0.55; taken.push([cx - r, cy - r, cx + r, cy + r, null]); });
    if (small) for (var f = 0; f < 4; f++) if (this.ty) taken.push([8, this.ty[f] - 13, [64, 64, 82, 108][f], this.ty[f] + 4, null]);
    var list = this.w.nodes.filter(function (n) { return me.up(n.floor) > 0.6 && (n.lit || !me.some || n === me.hover); }), ill = function (n) { return BAD[me.stateOf(n)] || n.blamed; };
    list.forEach(function (n) {
      n.want = n === me.focus ? 1e5 : n === me.hover ? 9e4 : tags[n.id] ? 8e4 : (n.lit && me.some ? 5e3 : 0) + n.rank + (ill(n) ? 500 : 0);
      // on a crowded floor a name may lie over a small dot, never over a big one
      if (list.length < 80 || n.want >= 40 && (me.some || n.up.length > 9)) { var rr = n.sr * (ill(n) ? 2 : 1); taken.push([n.sx - rr, n.sy - n.sr, n.sx + rr, n.sy + n.sr * (ill(n) ? 1.6 : 1), n, !ill(n) && n !== me.focus]); }
    });
    list.sort(function (a, b) { return b.want - a.want; });
    // on a phone each floor names its biggest few
    if (small && !this.some) { var per = [0, 0, 0, 0]; list = list.filter(function (n) { return n === me.hover || ill(n) || per[n.floor]++ < 6 || (n.box = null, n.slot = -1, false); }); }
    var room = small ? 60 : list.length > 80 ? 44 : 60;
    list.forEach(function (n, idx) {
      var me1 = n === me.focus, sub = kid[n.id], tag = tags[n.id], must = me1 || n === me.hover || (n.lit && me.some);
      var fs = me1 ? 17 : small ? 12 : 13 * (must ? 1.03 : 1), name = n.short;
      g.font = (me1 ? '600 ' : must ? '600 ' : '500 ') + (fs * (me1 ? 1 : z)).toFixed(1) + 'px ' + (me1 ? t.head : t.body);
      var tw = g.measureText(name).width, lh = fs * z * 1.16, sw = 0;
      if (sub) { var f1 = g.font; g.font = '500 ' + (small ? 11 : 12) + 'px ' + t.body; sw = g.measureText(sub).width; g.font = f1; }
      var bw = Math.max(tw, sw) + (tag ? 18 : 4), bh = lh + (sub ? 14 : 0) + (tag ? 9 : 0), r = n.sr, gap = me1 ? 9 : 5, b, ok = -1, best, tries = must ? 20 : small || list.length > 80 ? 4 : 8, lo = r + gap + (me1 ? r * 0.5 : 2), above = n.lit && me.some && !me1 && !n.aimed; // an arrow lands on top of what is used
      function box(s) {
        var ring = Math.floor(s / 4), o = ring * 17, x = n.sx, y = n.sy;
        if (s < 4 && above) s = [3, 1, 2, 0][s];
        if (s < 4) {
          if (s === 0) return [x - bw / 2, y + lo, x + bw / 2, y + lo + bh];
          if (s === 1) return [x + r + gap, y - bh / 2, x + r + gap + bw, y + bh / 2];
          if (s === 2) return [x - r - gap - bw, y - bh / 2, x - r - gap, y + bh / 2];
          return [x - bw / 2, y - r - gap - bh + (sub ? -2 : 3), x + bw / 2, y - r - gap + (sub ? -2 : 3)];
        }
        var sx = s % 2 ? 1 : -1, sy = s % 4 < 2 ? 1 : -1, cx = x + sx * (r + bw / 2 + 2 + o * 0.5), cy = y + sy * (r + bh / 2 + o);
        return [cx - bw / 2, cy - bh / 2, cx + bw / 2, cy + bh / 2];
      }
      function free(q, pad) {
        if (q[0] < 4 || q[2] > w - 4 || q[1] < 4 || q[3] > h - 4) return false;
        for (var i = 0; i < taken.length; i++) { var o = taken[i]; if (o[4] !== n && !(tag && o[5]) && q[0] < o[2] + pad && q[2] > o[0] - pad && q[1] < o[3] + pad * 0.4 && q[3] > o[1] - pad * 0.4) return false; }
        return true;
      }
      if (must || idx < room) {
        if (n.slot >= 0 && free(b = box(n.slot), 1)) { ok = n.slot; best = b; }
        else for (var s = 0; s < tries + 4; s++) if (free(b = box(s < 4 ? s : s - 4), s < 4 ? 4 : 0)) { ok = s < 4 ? s : s - 4; best = b; break; }
        if (ok < 0 && must) { best = box(0); ok = 0; best[0] = clamp(best[0], 4, w - bw - 4); best[2] = best[0] + bw; }
      }
      n.slot = ok;
      n.la = me.snap ? (ok < 0 ? 0 : 1) : clamp(n.la + (ok < 0 ? -0.12 : 0.12), 0, 1);
      if (ok < 0) { n.box = null; return; }
      taken.push([best[0], best[1], best[2], best[3], n]); n.box = best;
      // a tag waits for its red line to arrive
      var late = tag ? clamp(Math.min.apply(0, n.link.filter(function (l) { return l.nm && l.b === n; }).map(function (l) { return l.g; })) * 5 - 4, 0, 1) : 1;
      var a = late * n.la * (must || !me.some ? 1 : 0.7) * Math.min(1, me.up(n.floor) * 1.4 - 0.4), x = (best[0] + best[2]) / 2, y = best[1] + lh * 0.8;
      if (a <= 0) return;
      if (ok > 3) { g.globalAlpha = a * 0.5; g.strokeStyle = t.text2; g.lineWidth = 1; g.beginPath(); g.moveTo(n.sx, n.sy); g.lineTo(clamp(n.sx, best[0], best[2]), n.sy < best[1] ? best[1] : best[3]); g.stroke(); }
      g.globalAlpha = a; g.textAlign = 'center'; g.lineJoin = 'round';
      if (tag) {
        g.globalAlpha = a * 0.96; g.fillStyle = t.tagbg; round(g, best[0], best[1], bw, bh, 9); g.fill();
        y += 3.5; g.globalAlpha = a; g.fillStyle = t.tagfg; g.fillText(name, x, y);
        g.font = '500 ' + (small ? 11 : 12) + 'px ' + t.body; g.fillText(sub, x, y + 14.5);
      } else {
        g.strokeStyle = t.halo; g.lineWidth = 4.5; g.strokeText(name, x, y);
        g.fillStyle = me1 || must ? t.text : t.text2; g.fillText(name, x, y);
        if (sub) { g.font = '500 ' + (small ? 11 : 12) + 'px ' + t.body; g.lineWidth = 4; g.strokeText(sub, x, y + 14.5); g.fillStyle = t.text2; g.fillText(sub, x, y + 14.5); }
      }
      g.globalAlpha = 1;
    });
  };
  function round(g, x, y, w, h, r) { g.beginPath(); g.moveTo(x + r, y); g.arcTo(x + w, y, x + w, y + h, r); g.arcTo(x + w, y + h, x, y + h, r); g.arcTo(x, y + h, x, y, r); g.arcTo(x, y, x + w, y, r); g.closePath(); }

  P.titles = function (g) {
    var t = this.theme;
    this.tb = []; // where the floor names stand at the left, so no other name lies on them
    for (var f = 0; f < 4; f++) {
      var u = this.up(f), p = this.at(0, f * H, 0), y; if (!u) continue;
      g.globalAlpha = u; g.textAlign = 'left'; g.lineJoin = 'round'; g.strokeStyle = t.halo; g.lineWidth = 5;
      if (this.wide) {
        y = clamp(p[1], 60, this.vh - 60);
        g.font = '500 20px ' + t.head; g.strokeText(this.names[f], 24, y - 3); g.fillStyle = t.text; g.fillText(this.names[f], 24, y - 3);
        g.font = '400 13px ' + t.body; g.fillStyle = t.text2; g.strokeText(this.subs[f], 24, y + 17); g.fillText(this.subs[f], 24, y + 17);
        var sw = g.measureText(this.subs[f]).width; g.font = '500 20px ' + t.head;
        this.tb.push([20, y - 23, 28 + Math.max(sw, g.measureText(this.names[f]).width), y + 23]);
      } else {
        y = p[1] - R * this.m[4] * this.m[3] * 0.93; (this.ty = this.ty || [])[f] = y;
        g.font = '600 13px ' + t.head; g.strokeText(this.names[f], 12, y); g.fillStyle = t.text; g.fillText(this.names[f], 12, y);
      }
    }
    g.globalAlpha = 1;
  };

  P.draw = function (g, w, h, dpr) {
    var t = this.theme, me = this, q;
    this.fit(w, h); this.aim();
    g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, w, h);
    q = g.createRadialGradient(this.cx, h * 0.42, 20, this.cx, h * 0.5, Math.max(w, h) * 0.72);
    q.addColorStop(0, t.bg0); q.addColorStop(1, t.bg1); g.fillStyle = q; g.fillRect(0, 0, w, h);
    this.w.links.forEach(function (l) { for (var i = 0; i <= N; i++) { var p = l.p[i]; l.s[i] = me.at(p[0], p[1], p[2]); } });
    this.heads = []; this.lights = [];
    for (var f = 0; f < 4; f++) { this.floor(g, f); this.dots(g, f); this.lines(g, f); }
    if (this.some) this.lines(g, 0, true);
    if (this.focus) this.dots(g, this.focus.floor, this.focus); // a floor above never veils the chosen one
    this.arrows(g);
    this.titles(g); this.labels(g);
  };

  P.hit = function (x, y, touch) {
    var best = null, bd = 1e9, slack = touch ? 22 : 9, me = this;
    this.w.nodes.forEach(function (n) {
      if (n.sx === undefined || (touch || me.states) && me.some && !n.lit) return;
      var d = Math.hypot(n.sx - x, n.sy - y) - n.sr - (me.some && !n.lit ? -4 : 0), b = n.box;
      if (b && x > b[0] - 3 && x < b[2] + 3 && y > b[1] - 3 && y < b[3] + 3) d = Math.min(d, 0);
      if (d < slack && d < bd) { bd = d; best = n; }
    });
    if (best) return { node: best };
    this.w.links.forEach(function (l) {
      if (!l.want || l.g < 1) return;
      for (var i = 0; i < N; i++) {
        var a = l.s[i], b = l.s[i + 1], vx = b[0] - a[0], vy = b[1] - a[1], u = clamp(((x - a[0]) * vx + (y - a[1]) * vy) / (vx * vx + vy * vy || 1), 0, 1);
        var d = Math.hypot(a[0] + vx * u - x, a[1] + vy * u - y);
        if (d < slack && d < bd) { bd = d; best = l; }
      }
    });
    return best ? { link: best } : null;
  };

  /* ---------- 2. the page ---------- */

  function el(tag, cls, text) { var e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; if (tag === 'button') e.type = 'button'; return e; }
  function add(p) { for (var i = 1; i < arguments.length; i++) if (arguments[i]) p.appendChild(arguments[i]); return p; }
  function plural(n, one, many) { return n + ' ' + (n === 1 ? one : many); }
  // The verb for these links: "can" where the sources show no more than that.
  function verb(list) {
    var can = list.filter(function (l) { return l.can; }).length, one = list.length === 1;
    if (!can) return one ? 'uses' : 'use';
    return can === list.length ? 'can use' : one ? 'uses or can use' : 'use or can use';
  }
  // The same of one service, for what it uses.
  function itsVerb(list) {
    var can = list.filter(function (l) { return l.can; }).length;
    return !can ? 'uses' : can === list.length ? 'can use' : 'uses or can use';
  }
  function users(n) { return n.link.filter(function (l) { return l.a === n; }); }
  var WORDS = { operational: 'Operational', degraded: 'Degraded', 'partial-outage': 'Partial outage', 'major-outage': 'Major outage', 'no-data': 'Status not known', past: '' };
  var FLOORS = ['Clouds', 'Models', 'Gateways', 'Apps and tools'], UNDER = ['what it all runs on', 'what gets called', 'they pass requests on', 'what people use'];
  var ICON = {
    left: 'M9 5 4 10l5 5M4 10h8a5 5 0 0 1 5 5', right: 'm11 5 5 5-5 5m5-5H8a5 5 0 0 0-5 5', plus: 'M10 4v12M4 10h12', minus: 'M4 10h12',
    reset: 'M4 10a6 6 0 1 0 2-4.5L4 7m0-4v4h4', pause: 'M7 4v12M13 4v12', play: 'm6 4 10 6-10 6z', back: 'm12 4-6 6 6 6', next: 'm8 4 6 6-6 6'
  };
  function icon(name) {
    var ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg'), p = document.createElementNS(ns, 'path');
    s.setAttribute('viewBox', '0 0 20 20'); s.setAttribute('aria-hidden', 'true'); p.setAttribute('d', ICON[name]); s.appendChild(p); return s;
  }
  function tool(name, label) { var b = el('button', 'o3d-btn'); b.setAttribute('aria-label', label); b.title = label; b.appendChild(icon(name)); return b; }

  function readTheme(sec) {
    var c = getComputedStyle(sec), t = { light: sec.getAttribute('data-theme') === 'light' };
    function v(n) { return c.getPropertyValue('--o3d-' + n).trim(); }
    ['bg0', 'bg1', 'deep', 'slab', 'line', 'hot', 'ok', 'warn', 'part', 'bad', 'none', 'shade', 'text', 'text2', 'halo', 'tagbg', 'tagfg', 'head', 'body'].forEach(function (n) { t[n] = v(n); });
    ['veil', 'glow', 'dim', 'pool', 'mirror'].forEach(function (n) { t[n] = +v(n); });
    t.top = v('top').split(/\s+/).map(Number); t.tint = v('tint').split(/\s+/);
    return t;
  }

  // carry is what an earlier mount of the same view hands on (see renew).
  function mount(sec, carry) {
    var start = sec.getAttribute('data-start') || '', dead = false, soon = 0, flash = 0;
    var get = function (e, k) { return e.getAttribute('data-' + k) || ''; };
    var nodes = [].map.call(sec.querySelectorAll('[data-node]'), function (e) {
      var a = e.querySelector('a');
      return { id: get(e, 'node'), name: (a || e).textContent.trim(), short: get(e, 'short') || (a || e).textContent.trim(), floor: +get(e, 'floor'), state: get(e, 'state') || 'no-data', detail: get(e, 'detail'), alias: get(e, 'alias'), href: a ? a.getAttribute('href') : '' };
    });
    var rows = [].slice.call(sec.querySelectorAll('[data-link]'));
    var links = rows.map(function (e) { return { from: get(e, 'from'), to: get(e, 'to'), whole: get(e, 'strength') === 'whole', claim: get(e, 'claim') || 'uses', can: e.hasAttribute('data-can'), row: e }; });
    var replays = [].map.call(sec.querySelectorAll('[data-replay]'), function (e) {
      return { id: get(e, 'replay'), focus: get(e, 'focus'), el: e, title: e.querySelector('[data-title]').textContent, date: e.querySelector('[data-date]').textContent, sum: e.querySelector('[data-sum]').textContent, end: e.querySelector('[data-end]'), steps: [].slice.call(e.querySelectorAll('[data-step]')) };
    });
    var w = layout(nodes, links), theme = readTheme(sec), scene, still = matchMedia('(prefers-reduced-motion: reduce)');
    var listBox = sec.querySelector('[data-links]');
    scene = new Scene(w, theme, function (a, b) { var c = document.createElement('canvas'); c.width = a; c.height = b; return c; });

    /* the frame */
    var stage = el('div', 'o3d-stage'), cv = el('canvas'), g = cv.getContext('2d'), badge = el('div', 'o3d-badge'), tip = el('div', 'o3d-tip'), say = el('p', 'o3d-sr');
    stage.tabIndex = 0; stage.setAttribute('role', 'group');
    stage.setAttribute('aria-label', 'Picture in three dimensions of four floors, from the bottom: clouds, models, gateways, apps and tools. An arrow points from a service to what it uses. The list beside it holds the same facts. Arrow keys turn it, plus and minus zoom, N and P step through the services, Enter picks one, Escape goes back.');
    cv.setAttribute('aria-hidden', 'true'); badge.hidden = tip.hidden = true; say.setAttribute('role', 'status');
    var tools = el('div', 'o3d-tools'), bl = tool('left', 'Turn left'), br = tool('right', 'Turn right'), bo = tool('minus', 'Zoom out'), bi = tool('plus', 'Zoom in'), bz = tool('reset', 'Reset the view'), bm = tool('pause', 'Pause motion');
    add(tools, bl, br, bo, bi, bz, bm);
    var legend = el('ul', 'o3d-legend');
    [['arrow', 'An arrow points from a service to what it uses.'], ['whole', 'the whole service uses it'], ['part', 'one part, or one of several'], ['named', 'the service named it as the cause']].forEach(function (x) { var li = el('li', 'o3d-key-' + x[0], x[1]); li.insertBefore(el('i', 'o3d-k-' + x[0]), li.firstChild); legend.appendChild(li); });
    var keys = el('p', 'o3d-keys', '← → turn   ↑ ↓ tilt   + − zoom   N next service   Enter pick   Esc back'); keys.setAttribute('aria-hidden', 'true');
    var cta = el('button', 'o3d-cta'), ct = el('span'); cta.hidden = true;
    if (replays[0]) { cta.appendChild(icon('play')); add(ct, el('b', '', 'Watch it happen: ' + replays[0].title), el('small', '', 'Past outage, ' + replays[0].date)); cta.appendChild(ct); cta.onclick = function () { go(replays[0].id); }; }
    add(stage, cv, badge, legend, cta, tools, keys, tip);
    var panel = el('div', 'o3d-panel'), bar = el('div', 'o3d-search combo'), home = el('div', 'o3d-home'), view = el('div', 'o3d-view');
    view.hidden = true; add(panel, bar, say, home, view);
    [].slice.call(sec.children).forEach(function (c) { c.hidden = true; });
    add(sec, stage, panel); sec.classList.add('o3d-on');

    /* what is shown */
    var cur = { id: null, replay: null, step: 0 }, playing = 0, dirty = true, touched = false, flow = carry ? carry.flow : !still.matches, seen = true;

    function park() { rows.forEach(function (r) { listBox.appendChild(r); r.hidden = false; var d = r.querySelector('details'); if (d) d.open = false; }); replays.forEach(function (r) { var ol = r.el.querySelector('[data-steps]'); r.steps.forEach(function (s) { s.removeAttribute('aria-current'); s.className = ''; ol.appendChild(s); }); r.el.appendChild(r.end); }); }
    function group(title, note, list, cls) {
      if (!list.length) return null;
      var s = el('section', 'o3d-group ' + (cls || '')), ul = el('ul'); s.appendChild(el('h3', '', title)); if (note) s.appendChild(el('p', 'o3d-note', note));
      list.forEach(function (l) { ul.appendChild(l.row); }); s.appendChild(ul); return s;
    }
    function backBtn(text) { var b = el('button', 'o3d-back'); b.appendChild(icon('back')); b.appendChild(document.createTextNode(text)); b.onclick = function () { go(''); }; return b; }
    function pill(st) { var p = el('span', 'o3d-pill o3d-st-' + st, WORDS[st]); return p; }

    function showHome() {
      park(); view.hidden = true; home.hidden = false; view.textContent = '';
      say.textContent = '';
    }
    function showService(n) {
      park(); home.hidden = true; view.hidden = false; view.textContent = '';
      var inn = w.links.filter(function (l) { return l.a === n; }), out = w.links.filter(function (l) { return l.b === n; });
      var by = function (c) { return inn.filter(function (l) { return l.claim === c; }); }, named = by('named'), h = el('h2', '', n.name), head = el('div', 'o3d-head'), bad = BAD[n.state];
      h.tabIndex = -1; add(head, h, pill(n.state)); add(view, backBtn('All services'), head);
      if (n.detail) view.appendChild(el('p', 'o3d-note', 'Its status page says: “' + n.detail + '”.'));
      var big = el('p', 'o3d-count');
      if (inn.length) { add(big, el('b', '', String(inn.length)), el('span', '', (inn.length === 1 ? ' service here ' : ' services here ') + verb(inn) + ' ' + n.name)); view.appendChild(big); }
      else view.appendChild(el('p', 'o3d-lead', 'We found no public proof that a service here uses ' + n.name + '.'));
      if (inn.length && (bad || named.length)) view.appendChild(el('p', 'o3d-lead', named.length ? plural(named.length, 'says', 'say') + ' ' + n.name + ' caused its trouble.' : 'We have found none of them naming ' + n.name + ' as the cause.'));
      else if (inn.length) view.appendChild(el('p', 'o3d-note', 'Using it does not mean they fail with it.'));
      var use = by('uses').sort(function (a, b) { return b.whole - a.whole || (a.b.name < b.b.name ? -1 : 1); });
      add(view, group('Say ' + n.name + ' caused it', '', named, 'o3d-in o3d-bad'),
        group((use.length && use.every(function (l) { return l.can; }) ? 'Can use ' : use.some(function (l) { return l.can; }) ? 'Use or can use ' : 'Use ') + n.name, '', use, 'o3d-in'),
        group('What ' + n.name + ' ' + itsVerb(out), '', out, 'o3d-out'));
      if (n.href) { var a = el('a', 'o3d-more', n.name + ' status page →'); a.href = n.href; if (sec.hasAttribute('data-newtab')) { a.target = '_blank'; a.rel = 'noopener'; } view.appendChild(a); }
      say.textContent = n.name + '. ' + plural(inn.length, 'service', 'services') + ' ' + verb(inn) + ' it. It ' + itsVerb(out) + ' ' + out.length + '.';
      panel.scrollTop = 0; return h;
    }
    function subs() {
      var f = scene.focus;
      scene.subs = [0, 1, 2, 3].map(function (i) {
        if (!f || cur.replay) return UNDER[i];
        var on = function (l) { return l.a === f && l.b.floor === i; }, of = function (l) { return l.b === f && l.a.floor === i; };
        var u = f.link.filter(on), d = f.link.filter(of);
        return u.length ? u.length + ' of ' + w.floors[i].length + ' ' + verb(u) + ' it' : d.length ? 'it ' + itsVerb(d) + ' ' + d.length + ' of ' + w.floors[i].length : 'no proven link';
      });
    }
    function face(n) {
      // turn the chosen one to the front, the short way round
      var c = scene.to, y = Math.atan2(-n.x, n.z), d = y - c.yaw; d -= TAU * Math.round(d / TAU);
      if (Math.hypot(n.x, n.z) > 60) c.yaw += clamp(d, -1.9, 1.9);
      c.pitch = 0.31; c.zoom = 1; c.px = c.py = 0;
    }
    function clear() { stop(); scene.hot = scene.hover = null; tip.hidden = true; }
    function select(id) {
      clear(); cur.id = id; cur.replay = null; scene.claims = scene.states = null; badge.hidden = true; cta.hidden = !!id || !replays.length; sec.classList.toggle('o3d-open', !id); room(); keepOff();
      scene.pick(id); subs(); sec.classList.remove('o3d-past'); later();
      var h = id ? showService(w.by[id]) : showHome();
      if (id) face(w.by[id]); else { scene.to.zoom = 1; scene.to.px = scene.to.py = 0; scene.to.pitch = 0.31; }
      wake(); return h;
    }

    /* a past outage, step by step */
    function showReplay(r) {
      clear(); cta.hidden = true; sec.classList.remove('o3d-open'); park(); cur.id = null; cur.replay = r; home.hidden = true; view.hidden = false; view.textContent = ''; sec.classList.add('o3d-past');
      var h = el('h2', '', r.title), ol = el('ol', 'o3d-steps'), ctl = el('div', 'o3d-play'), prev = tool('back', 'Step back'), pp = tool('play', 'Play'), next = tool('next', 'Next step');
      h.tabIndex = -1; r.steps.forEach(function (s, i) { ol.appendChild(s); s.onclick = function (e) { if (e.target.closest('a')) return; stop(); step(i); }; });
      prev.onclick = function () { stop(); if (cur.step) step(cur.step - 1); }; next.onclick = function () { stop(); if (cur.step < r.steps.length - 1) step(cur.step + 1); };
      pp.onclick = function () { if (playing) stop(); else { if (cur.step >= r.steps.length - 1) step(0); play(); } };
      r.pp = pp; r.prev = prev; r.next = next; add(ctl, prev, pp, next, r.pos = el('span', 'o3d-pos'));
      r.proof = el('div'); r.end.hidden = false; ['focusin', 'pointerdown'].forEach(function (x) { r.proof.addEventListener(x, stop); ol.addEventListener(x, function (e) { if (e.target.closest('a')) stop(); }); });
      add(view, backBtn('All services'), el('p', 'o3d-tag', 'Past outage · ' + r.date), h, ctl, ol, r.end, r.proof);
      if (w.by[r.focus]) face(w.by[r.focus]);
      r.shown = null; panel.scrollTop = 0; step(0); if (flow) play(); return h;
    }
    function step(i) {
      var r = cur.replay; if (!r) return; i = clamp(i, 0, r.steps.length - 1); cur.step = i;
      var s = r.steps[i]; scene.states = {}; scene.claims = {};
      get(s, 'states').split(/\s+/).forEach(function (x) { x = x.split(':'); if (w.by[x[0]]) scene.states[x[0]] = x[1]; });
      get(s, 'claims').split(/\s+/).forEach(function (x) { x = x.split('='); if (x[1]) scene.claims[x[0]] = x[1]; });
      r.steps.forEach(function (e, j) { e.className = j < i ? 'o3d-done' : j === i ? 'o3d-now' : ''; if (j === i) e.setAttribute('aria-current', 'step'); else e.removeAttribute('aria-current'); });
      r.prev.setAttribute('aria-disabled', i === 0); r.next.setAttribute('aria-disabled', i === r.steps.length - 1); r.pos.textContent = 'Step ' + (i + 1) + ' of ' + r.steps.length;
      scene.pick(r.focus && w.by[r.focus] ? r.focus : null); scene.some = true; subs(); if (still.matches) scene.settle();
      badge.hidden = false; badge.textContent = '';
      add(badge, el('span', 'o3d-tag', 'Past outage · ' + r.date), el('b', '', get(s, 'at')), el('p', '', get(s, 'say')));
      room();
      say.textContent = get(s, 'at') + '. ' + get(s, 'say');
      var lit = w.links.filter(function (l) { return scene.claims[l.from + '>' + l.to]; }), key = lit.map(function (l) { return l.i; }).join();
      if (key !== r.shown) { // an open quote stays put while the links are the same
        r.shown = key; rows.forEach(function (x) { if (r.proof.contains(x)) listBox.appendChild(x); }); r.proof.textContent = '';
        var G = group('The links in this step', 'What we hold today. Open one for its source.', lit, 'o3d-out o3d-both'); if (G) r.proof.appendChild(G);
      }
      if (panel.scrollHeight > panel.clientHeight + 4) { var y = s.offsetTop; if (y < panel.scrollTop + 84 || y + s.offsetHeight > panel.scrollTop + panel.clientHeight) panel.scrollTop = y - 180; }
      wake();
    }
    function room() { var small = scene.size && scene.size[0] < 620; if (cur.replay) scene.to.top = small ? badge.offsetTop + badge.offsetHeight + 22 : 62; else scene.to.top = small || cta.hidden ? 0 : 76; }
    // each step stays up long enough to read
    function play() {
      var r = cur.replay; swap(r.pp, 'pause', 'Pause');
      (function wait() {
        var words = r.steps[cur.step].textContent.split(/\s+/).length;
        playing = setTimeout(function () { if (!seen || document.hidden) return wait(); if (cur.step >= r.steps.length - 1) return stop(); step(cur.step + 1); if (cur.step >= r.steps.length - 1) stop(); else wait(); }, Math.max(3400, 1800 + words * 230));
      })();
    }
    function stop() { clearTimeout(playing); playing = 0; if (cur.replay) swap(cur.replay.pp, 'play', 'Play'); }
    function swap(b, i, label) { b.replaceChild(icon(i), b.firstChild); b.title = label; b.setAttribute('aria-label', label); }

    /* the address: #aws, #aws-2026-07-16. The browser's Back button goes back here too. */
    function apply(move) {
      var k, r, h; try { k = decodeURIComponent(location.hash.slice(1)); } catch (e) { k = '?'; }
      r = replays.filter(function (x) { return x.id === k; })[0];
      var all = k === 'all' && !!w.by[start]; // "All services", where the page opens on one
      if (all) k = '';
      else if (k && !r && !w.by[k]) { if (cur.up) return; k = ''; } // some other place on the page
      if (!k && !all && w.by[start]) k = start;
      cur.up = 1;
      if (r) h = showReplay(r); else if (k) h = select(k); else { select(null); h = back && back.offsetParent ? back : home.querySelector('h2'); }
      if (!move) return;
      h.focus({ preventScroll: true }); var b = stage.getBoundingClientRect();
      if (k && panel.getBoundingClientRect().top >= b.bottom - 2 && (b.top < 0 || b.top > innerHeight * 0.4)) stage.scrollIntoView({ block: 'start', behavior: still.matches ? 'auto' : 'smooth' });
    }
    var back = null;
    function go(k) {
      if (k && !cur.id && !cur.replay) back = document.activeElement;
      if (!k && w.by[start]) k = 'all';
      if (location.hash.slice(1) === k) return apply(true);
      var y = root.scrollY; location.hash = k; if (!k) root.scrollTo(0, y); // an empty address would jump to the top
    }
    function onHash() { apply(panel.contains(document.activeElement) || document.activeElement === document.body || document.activeElement === cta); }
    addEventListener('hashchange', onHash);

    /* the opening panel */
    (function () {
      var top = nodes.slice().sort(function (a, b) { return b.up.length - a.up.length || b.rank - a.rank; }).filter(function (n) { return n.up.length; }).slice(0, 5), max = top[0] ? top[0].up.length : 1, ul = el('ul', 'o3d-top'), rl = el('ul', 'o3d-replays');
      var h0 = el('h2', '', 'Pick one to see who uses it'); h0.tabIndex = -1; home.appendChild(h0);
      home.appendChild(el('p', 'o3d-note', w.nodes.length + ' services, ' + w.links.length + ' proven connections. Open any one for its source.'));
      top.forEach(function (n) { var li = el('li'), b = el('button'), m = el('i'); m.style.width = n.up.length / max * 100 + '%'; b.onclick = function () { go(n.id); }; add(b, el('span', 'o3d-dot o3d-st-' + n.state), el('b', '', n.name), el('span', 'o3d-n', n.up.length + ' ' + verb(users(n)) + ' it'), m); add(ul, add(li, b)); });
      home.appendChild(ul);
      var all = el('details', 'o3d-all'); all.appendChild(el('summary', '', 'All ' + nodes.length + ' services'));
      [3, 2, 1, 0].forEach(function (f) { var u = el('ul'); all.appendChild(el('h3', '', FLOORS[f])); w.floors[f].slice().sort(function (a, b) { return a.name.toLowerCase() < b.name.toLowerCase() ? -1 : 1; }).forEach(function (n) { var b = el('button', '', n.name); if (BAD[n.state]) b.insertBefore(el('span', 'o3d-dot o3d-st-' + n.state), b.firstChild); b.onclick = function () { go(n.id); }; add(u, add(el('li'), b)); }); all.appendChild(u); });
      home.appendChild(all);
      if (replays.length) {
        home.appendChild(el('h2', '', 'Replay a real outage'));
        replays.forEach(function (r) { var li = el('li'), b = el('button'), t = el('span'); b.appendChild(icon('play')); add(t, el('b', '', r.title), el('small', '', r.date + '. ' + r.sum)); b.appendChild(t); b.onclick = function () { go(r.id); }; add(rl, add(li, b)); });
        home.appendChild(rl);
      }
      var how = sec.querySelector('[data-how]'); if (how) { how.hidden = false; home.appendChild(how); }
    })();

    /* search */
    (function () {
      var id = 'o3d-q' + Math.random().toString(36).slice(2, 7), lab = el('label', 'o3d-sr', 'Search a service'), q = el('input'), ul = el('ul', 'combo-list'), at = -1, got = [];
      lab.htmlFor = q.id = id; ul.id = id + 'l'; q.type = 'search'; q.placeholder = 'Search a service'; q.autocomplete = 'off'; q.spellcheck = false;
      q.setAttribute('role', 'combobox'); q.setAttribute('aria-expanded', 'false'); q.setAttribute('aria-controls', ul.id); q.setAttribute('aria-autocomplete', 'list'); ul.setAttribute('role', 'listbox'); ul.setAttribute('aria-label', 'Services'); ul.hidden = true;
      function paint() { [].forEach.call(ul.children, function (li, i) { if (li.getAttribute('role') === 'option') li.setAttribute('aria-selected', i === at); }); if (at >= 0) { q.setAttribute('aria-activedescendant', ul.children[at].id); ul.children[at].scrollIntoView({ block: 'nearest' }); scene.hover = got[at]; } else { q.removeAttribute('aria-activedescendant'); scene.hover = null; } wake(); }
      function open() {
        var s = q.value.trim().toLowerCase(); ul.textContent = ''; at = -1;
        got = !s ? [] : nodes.filter(function (n) { return (n.name + ' ' + n.short + ' ' + n.alias).toLowerCase().indexOf(s) >= 0; }).sort(function (a, b) { return (b.name.toLowerCase().indexOf(s) === 0) - (a.name.toLowerCase().indexOf(s) === 0) || b.rank - a.rank; }).slice(0, 8);
        got.forEach(function (n, i) { var li = el('li'); li.id = ul.id + i; li.setAttribute('role', 'option'); add(li, el('span', 'o3d-dot o3d-st-' + n.state), el('b', '', n.name), el('small', '', FLOORS[n.floor])); li.onmousedown = function (e) { e.preventDefault(); take(i); }; ul.appendChild(li); });
        if (s && !got.length) { ul.appendChild(el('li', 'o3d-none', 'We hold no proven link for that one yet.')); say.textContent = ul.textContent; }
        ul.hidden = !s; q.setAttribute('aria-expanded', String(!!s)); if (got.length) at = 0; paint();
      }
      function shut() { ul.hidden = true; q.setAttribute('aria-expanded', 'false'); at = -1; paint(); }
      function take(i) { if (!got[i]) return; var n = got[i]; q.value = ''; shut(); go(n.id); }
      q.oninput = open; q.onblur = shut;
      q.onkeydown = function (e) {
        if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { if (ul.hidden) open(); if (got.length) { at = (at + (e.key === 'ArrowDown' ? 1 : got.length - 1)) % got.length; paint(); } e.preventDefault(); }
        else if (e.key === 'Enter') { take(Math.max(at, 0)); e.preventDefault(); } else if (e.key === 'Escape') { if (ul.hidden && !q.value) return; q.value = ''; shut(); e.stopPropagation(); }
      };
      add(bar, lab, q, ul);
    })();

    /* turning, zooming, picking */
    function zoomAt(f, x, y) {
      var c = scene.to, z = clamp(c.zoom * f, 0.8, 4), k = z / c.zoom, X = x - scene.cx, Y = y - scene.cy, m = (z - 1) * 0.8;
      c.px = X - (X - c.px) * k; c.py = Y - (Y - c.py) * k; c.zoom = z;
      if (z <= 1) c.px = c.py = 0; else { c.px = clamp(c.px, -scene.vw * m, scene.vw * m); c.py = clamp(c.py, -scene.vh * m, scene.vh * m); }
      wake();
    }
    // a service that is not drawn yet has no place to zoom on
    function zoomBtn(f) { var n = scene.focus && scene.focus.sx !== undefined ? scene.focus : null; touched = true; zoomAt(f, n ? n.sx : scene.cx, n ? n.sy : scene.cy); }
    function turn(y, p) { touched = true; scene.to.yaw += y; scene.to.pitch = clamp(scene.to.pitch + p, 0.1, 0.5); wake(); }
    bl.onclick = function () { turn(-0.42, 0); }; br.onclick = function () { turn(0.42, 0); }; bi.onclick = function () { zoomBtn(1.35); }; bo.onclick = function () { zoomBtn(1 / 1.35); };
    bz.onclick = function () { var c = scene.to; c.yaw = scene.cam.yaw - ((scene.cam.yaw + 0.5) - TAU * Math.round((scene.cam.yaw + 0.5) / TAU)); c.pitch = 0.31; c.zoom = 1; c.px = c.py = 0; if (scene.focus) face(scene.focus); wake(); };
    function motion(on) { flow = on; if (!on) stop(); swap(bm, on ? 'pause' : 'play', on ? 'Pause motion' : 'Play motion'); wake(); }
    bm.onclick = function () { motion(!flow); };
    function onStill() { motion(!still.matches); }
    still.addEventListener && still.addEventListener('change', onStill);

    var fingers = {}, moved = 0, last = null, spin = 0;
    function xy(e) { var b = cv.getBoundingClientRect(); return [e.clientX - b.left, e.clientY - b.top]; }
    cv.addEventListener('pointerdown', function (e) { if (e.button) return; fingers[e.pointerId] = xy(e); moved = 0; spin = 0; last = null; try { cv.setPointerCapture(e.pointerId); } catch (x) { /* gone already */ } });
    cv.addEventListener('pointermove', function (e) {
      var p = xy(e), o = fingers[e.pointerId], ids = Object.keys(fingers);
      if (!o) { if (e.pointerType !== 'touch') over(p); return; }
      var dx = p[0] - o[0], dy = p[1] - o[1]; moved += Math.abs(dx) + Math.abs(dy); fingers[e.pointerId] = p;
      if (ids.length > 1) {
        var a = fingers[ids[0]], b = fingers[ids[1]], d = Math.hypot(a[0] - b[0], a[1] - b[1]), mx = (a[0] + b[0]) / 2, my = (a[1] + b[1]) / 2;
        if (last) { zoomAt(d / last[0], mx, my); if (scene.to.zoom > 1) { scene.to.px += mx - last[1]; scene.to.py += my - last[2]; } now(); } last = [d, mx, my]; touched = true; return;
      }
      if (moved < 5) return; tip.hidden = true; cv.style.cursor = 'grabbing'; touched = true;
      if (e.shiftKey && scene.to.zoom > 1) { scene.to.px += dx; scene.to.py += dy; } else { spin = dx * 0.0062; turn(spin, e.pointerType === 'touch' ? 0 : dy * 0.004); }
      now();
    });
    function now() { ['yaw', 'pitch', 'zoom', 'px', 'py'].forEach(function (k) { scene.cam[k] = scene.to[k]; }); wake(); }
    function lift(e) {
      if (!fingers[e.pointerId]) return; delete fingers[e.pointerId]; last = null; cv.style.cursor = '';
      if (e.type === 'pointerup' && moved < 6) { var t = scene.hit.apply(scene, xy(e).concat(e.pointerType === 'touch')); var c = cur.replay && t && t.node && t.node.link.filter(function (l) { return scene.claims[l.from + '>' + l.to]; })[0]; if (c) openLink(c); else if (t && t.node) go(t.node.id); else if (t && t.link) openLink(t.link); else if (!cur.replay && cur.id && e.pointerType !== 'touch') go(''); }
      else if (!still.matches && Math.abs(spin) > 0.004) { scene.to.yaw += clamp(spin * 9, -0.6, 0.6); wake(); }
    }
    cv.addEventListener('pointerup', lift); cv.addEventListener('pointercancel', lift);
    cv.addEventListener('pointerleave', function () { if (scene.hover || scene.hot) { scene.hover = scene.hot = null; wake(); } tip.hidden = true; });
    cv.addEventListener('wheel', function (e) { if (!e.ctrlKey && !e.metaKey) return; e.preventDefault(); touched = true; var p = xy(e); zoomAt(Math.exp(-clamp(e.deltaY, -60, 60) * 0.01), p[0], p[1]); }, { passive: false });
    function over(p) {
      var t = scene.hit(p[0], p[1]), n = t && t.node || null, l = t && t.link || null;
      cv.style.cursor = t ? 'pointer' : ''; tip.hidden = !l;
      if (l) { tip.textContent = l.row.querySelector('summary b').parentNode.textContent + '. Click for the source.'; tip.style.left = clamp(p[0], 120, scene.vw - 120) + 'px'; tip.style.top = p[1] - 14 + 'px'; }
      if (n !== scene.hover || l !== scene.hot) { scene.hover = n; scene.hot = l; wake(); }
    }
    function openLink(l) {
      var d = l.row.querySelector('details'); if (!view.contains(l.row)) return; if (d) d.open = true;
      l.row.classList.add('o3d-flash'); flash = setTimeout(function () { l.row.classList.remove('o3d-flash'); }, 1600);
      l.row.scrollIntoView({ block: 'nearest', behavior: still.matches ? 'auto' : 'smooth' }); var s = d && d.querySelector('summary'); if (s) s.focus({ preventScroll: true });
    }
    // a row lights its own link in the picture, and offers the service at its other end
    w.links.forEach(function (l) {
      function on() { scene.hot = l; wake(); } function off() { if (scene.hot === l) { scene.hot = null; wake(); } }
      l.row.addEventListener('pointerenter', on); l.row.addEventListener('pointerleave', off); l.row.addEventListener('focusin', on); l.row.addEventListener('focusout', off);
      var box = l.row.querySelector('details > :last-child'), b = el('button', 'o3d-jump');
      if (box) { l.row.addEventListener('toggle', function () { var o = scene.focus === l.a ? l.b : l.a; b.textContent = 'See ' + o.name; b.onclick = function () { go(o.id); }; }, true); box.appendChild(b); }
    });
    stage.addEventListener('keydown', function (e) {
      if (e.altKey || e.ctrlKey || e.metaKey || e.target !== stage) return;
      var k = e.key, pool, i;
      if (k === 'ArrowLeft') turn(-0.16, 0); else if (k === 'ArrowRight') turn(0.16, 0); else if (k === 'ArrowUp') turn(0, 0.07); else if (k === 'ArrowDown') turn(0, -0.07);
      else if (k === '+' || k === '=') zoomBtn(1.25); else if (k === '-' || k === '_') zoomBtn(0.8); else if (k === '0' || k === 'Home') bz.onclick();
      else if (k === 'Escape') { if (!cur.id && !cur.replay) return; go(''); }
      else if (k === 'n' || k === 'N' || k === 'p' || k === 'P') {
        pool = nodes.filter(function (n) { return n !== scene.focus && (n.lit || !scene.some); }).sort(function (a, b) { return a.floor - b.floor || a.sx - b.sx; });
        if (!pool.length) return; i = pool.indexOf(scene.hover); i = k.toLowerCase() === 'n' ? (i + 1) % pool.length : (i <= 0 ? pool.length : i) - 1; scene.hover = pool[i]; say.textContent = pool[i].name + ', ' + FLOORS[pool[i].floor] + '. Enter picks it.'; wake();
      } else if (k === 'Enter' && scene.hover) go(scene.hover.id); else return;
      e.preventDefault();
    });
    sec.addEventListener('keydown', function (e) { if (e.key === 'Escape' && panel.contains(e.target) && (cur.id || cur.replay)) go(''); });

    /* drawing, only when something changed or moves, and only while it is on screen */
    var dpr = 1, cap = 2, raf = 0, before = 0, slow = 0, frames = 0, odd = false;
    function size() {
      var b = stage.getBoundingClientRect(); if (!b.width) return; dpr = Math.min(root.devicePixelRatio || 1, cap);
      cv.width = Math.round(b.width * dpr); cv.height = Math.round(b.height * dpr); scene.size = [b.width, b.height]; scene.foot = b.width < 620 ? 178 : 124; room(); keepOff(); dirty = true; wake();
    }
    // no name lies under the key or the buttons
    function keepOff() {
      var b = stage.getBoundingClientRect();
      scene.keep = [legend, tools].map(function (e) { var q = e.getBoundingClientRect(); return [q.left - b.left, q.top - b.top, q.right - b.left, q.bottom - b.top]; });
    }
    function wake() { dirty = true; if (!dead && !raf && seen && !document.hidden) { before = 0; raf = requestAnimationFrame(frame); } }
    function frame(t) {
      raf = 0; if (!scene.size) return;
      var gap = before ? t - before : 16, dt = Math.min(gap, 50) / 1000, ambient = flow, busy;
      // at rest, half the frames are enough for the small lights
      if (ambient && !dirty && !scene.busy && (odd = !odd) && gap < 20) { raf = requestAnimationFrame(frame); return; }
      before = t; scene.flow = flow;
      if (ambient && !touched && !scene.some && scene.rise === 1) scene.to.yaw = -0.5 + 0.09 * Math.sin((scene.time - 1.5) * 0.24);
      if (still.matches) { scene.settle(); busy = false; scene.time += dt; } else busy = scene.step(dt);
      scene.draw(g, scene.size[0], scene.size[1], dpr); mount.last = { gap: gap, busy: busy };
      if (busy && scene.busy) { slow += gap; if (++frames === 24) { if (slow / 24 > 26) { if (cap > 1) { cap = cap > 1.5 ? 1.5 : 1; size(); } else scene.fast = true; } slow = frames = 0; } } else slow = frames = 0;
      scene.busy = busy; dirty = false;
      if (seen && !document.hidden && (busy || ambient)) raf = requestAnimationFrame(frame);
    }
    var sizes = null, sights = null, looks;
    if (root.ResizeObserver) (sizes = new ResizeObserver(size)).observe(stage); else addEventListener('resize', size);
    if (root.IntersectionObserver) (sights = new IntersectionObserver(function (x) { seen = x[x.length - 1].isIntersecting; if (seen) wake(); }, { rootMargin: '80px' })).observe(stage);
    document.addEventListener('visibilitychange', wake);
    (looks = new MutationObserver(function () { scene.setTheme(readTheme(sec)); wake(); })).observe(sec, { attributes: true, attributeFilter: ['data-theme'] });
    if (document.fonts && document.fonts.ready) document.fonts.ready.then(wake);

    /* newer lists: hand over to a new mount, and leave nothing behind */

    // Not while the visitor is in the middle of something here.
    function busy() {
      var q = bar.querySelector('input');
      return !!cur.replay || Object.keys(fingers).length > 0 || document.activeElement === q && q.value !== '' || !!panel.querySelector('[data-link] details[open]');
    }
    // the end of any of those is the time to draw what waited
    function later() { clearTimeout(soon); soon = setTimeout(function () { if (!dead) renew(sec); }, 0); }
    ['toggle', 'focusout', 'input', 'pointerup', 'pointercancel'].forEach(function (x) { sec.addEventListener(x, later, true); });

    // A control is known again by its row, or by what it says.
    function mark(e) {
      var row = e.closest('[data-link]');
      return e.tagName + '|' + (row ? get(row, 'from') + '>' + get(row, 'to') + '|' + e.className : e.getAttribute('aria-label') || e.textContent);
    }
    function controls() { return [].filter.call(sec.querySelectorAll('button, a[href], summary, input, [tabindex]'), function (e) { return !e.closest('[hidden]'); }); }
    function keep() {
      var at = document.activeElement, slots = Object.create(null), c = { id: cur.id, flow: flow, touched: touched, cap: cap, fast: scene.fast, time: scene.time, scroll: panel.scrollTop, all: home.querySelector('.o3d-all').open, cam: {}, to: {}, slots: slots };
      for (var k in scene.to) { c.cam[k] = scene.cam[k]; c.to[k] = scene.to[k]; }
      w.nodes.forEach(function (n) { slots[n.id] = n.slot; });
      if (sec.contains(at)) c.focus = mark(at);
      return c;
    }
    function restore(c) {
      cur.up = 1; select(c.id && w.by[c.id] ? c.id : null);
      for (var k in c.to) if (k !== 'top') scene.to[k] = c.to[k];
      touched = c.touched; scene.time = c.time; scene.settle();
      // the camera goes on from where it was, not from where it was heading
      for (var j in c.cam) if (j !== 'top') scene.cam[j] = c.cam[j];
      w.nodes.forEach(function (n) { if (c.slots[n.id] !== undefined) n.slot = c.slots[n.id]; });
      home.querySelector('.o3d-all').open = c.all; panel.scrollTop = c.scroll;
      if (c.focus) {
        var to = controls().filter(function (e) { return mark(e) === c.focus; })[0] || (view.hidden ? home : view).querySelector('h2');
        to.focus({ preventScroll: true });
      }
    }
    function destroy() {
      dead = true; stop(); clearTimeout(soon); clearTimeout(flash); cancelAnimationFrame(raf); raf = 0;
      removeEventListener('hashchange', onHash); removeEventListener('resize', size); document.removeEventListener('visibilitychange', wake);
      still.removeEventListener && still.removeEventListener('change', onStill);
      if (sizes) sizes.disconnect(); if (sights) sights.disconnect(); looks.disconnect();
    }

    if (carry) { cap = carry.cap; scene.fast = carry.fast; if (!flow) motion(false); }
    else if (!still.matches) { scene.rise = 0; scene.cam.yaw = -1.25; scene.cam.pitch = 0.5; } else motion(false);
    size(); if (carry) restore(carry); else apply(false);
    return { scene: scene, go: go, wake: wake, busy: busy, keep: keep, destroy: destroy };
  }

  // Mounts the newer section that waits on this one, if the visitor is free.
  function renew(sec) {
    var next = sec.o3dNext, old = sec.o3d;
    if (!next || !old || old.busy()) return;
    var carry = old.keep(), fresh = document.importNode(next, true), theme = sec.getAttribute('data-theme');
    var x = root.scrollX, y = root.scrollY, box = sec.getBoundingClientRect();
    if (theme) fresh.setAttribute('data-theme', theme);
    old.destroy(); sec.o3dNext = null; sec.replaceWith(fresh); fresh.o3d = mount(fresh, carry);
    // a view above the screen that changed its height must not move the page
    if (box.bottom < 0) y += fresh.getBoundingClientRect().height - box.height;
    root.scrollTo({ left: x, top: y, behavior: 'instant' });
  }

  // The page's live refresh (htmx) has fetched this page again: a section of
  // another version is newer data.
  function fetched(e) {
    var x = e.detail && e.detail.xhr, sec = document.querySelector('[data-o3d]');
    if (!x || x.status !== 200 || !sec || !sec.o3d) return;
    var next = new DOMParser().parseFromString(x.responseText, 'text/html').querySelector('[data-o3d]');
    if (!next) return;
    sec.o3dNext = next.getAttribute('data-version') === sec.getAttribute('data-version') ? null : next;
    renew(sec);
  }

  root.Outage3D = { layout: layout, Scene: Scene, BAD: BAD, mount: mount };
  if (typeof module !== 'undefined' && module.exports) module.exports = root.Outage3D;
  if (typeof document !== 'undefined') {
    document.addEventListener('htmx:beforeSwap', fetched);
    var start = function () { [].forEach.call(document.querySelectorAll('[data-o3d]'), function (s) { if (!s.o3d) s.o3d = mount(s); }); };
    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start); else start();
  }
})(typeof window !== 'undefined' ? window : globalThis);
