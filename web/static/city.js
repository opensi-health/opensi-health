/* OpenSI Health: the city on the first screen. One building is one service.
 * Its windows are lit while it has no problem; with one they go dark and a
 * light stands over it. Where the page has a box for the visitor's own
 * address, the outline at the front is their project: it takes the name typed
 * there, and stays an outline because nobody has checked it yet. Our own code, no library, no request.
 *
 * The best-known services carry their logo as a lit sign on a tall tower, so
 * they are known before anybody hovers. The logos are one picture, their
 * makers' own and unchanged; the state shows in the ring of light round one.
 *
 * It reads what the page already says (#city-data, one entry a service), so
 * the picture and the words can't disagree, and it reads it again when the
 * live refresh brings newer ones. It is an extra: the page has given its
 * answer before this file loads. Where there is no WebGL, or the visitor asked
 * to save data, the same city is drawn once as a flat picture (paint). A
 * device that can't keep up gets one still picture too.
 *
 * The number of logos is fixed: ten on a wide screen, five on a narrow one. A
 * service with a problem takes the place of a healthy one until it is over.
 *
 * The company that hosts this site keeps the fourth place (data-host): nobody
 * takes it, and the note under the city says who that is. Its ring shows its
 * state like any other.
 *
 * Up to three companies can pay for one of those places (#city-sponsor). Such a
 * sign stands on a dark tower, says "Sponsor", has no ring of state, and stays
 * where it is whatever happens round it. It hides nothing that has a problem. A
 * narrow screen has one place for them, and they take turns there (pass).
 *
 * openSICity(box, stage) draws a city into any box with a canvas in it. With
 * stage, the caller gives the readings (set), the project (name) and the time
 * of each frame (draw), and nothing runs by itself; signs() says whether the
 * logos are there.
 */
window.openSICity = function (box, stage) {
  'use strict';

  var cv = box.querySelector('canvas');
  var still = matchMedia('(prefers-reduced-motion: reduce)'), calm = false;
  var save = !stage && navigator.connection && navigator.connection.saveData;
  var gl = !save && cv.getContext('webgl2', { alpha: true, antialias: true, premultipliedAlpha: true, powerPreference: 'low-power', preserveDrawingBuffer: !!stage });
  var flat = gl ? null : cv.getContext('2d');
  if (!gl && !flat) { box.setAttribute('data-off', ''); return; }
  if (flat) calm = true;

  /* One city in both themes, in the site's green: a lit face and a shaded
     face, pale roofs, and the far blocks fading into the page. Healthy is green, a service
     that is down is red, one with problems amber, and your own app stays
     green. By night it is the same city with the
     lights low and a few windows lit. The page says which (--city: day or night on
     its surface), so the picture follows the theme the visitor picked. */
  var day = false;
  function sky() { var d = getComputedStyle(box).getPropertyValue('--city').trim() === 'day'; if (d !== day) { day = d; return true; } return false; }
  sky();

  var BAD = { deg: 1, part: 2, maj: 3 };
  var RGB = { 1: [0.93, 0.66, 0.20], 2: [0.86, 0.20, 0.18], 3: [0.86, 0.20, 0.18] };

  /* ---------- the plan of the city ---------- */

  function hash(n) { var s = Math.sin(n * 127.1 + 311.7) * 43758.5453; return s - Math.floor(s); }

  /* A district is a slab with a grid of plots. The districts stand on shelves,
     the tallest at the back, and in each the tall ones stand in the middle.
     The same services in the same frame always make the same city. */
  function plan(list, shelves) {
    var by = {}, ds = [];
    list.forEach(function (s) { (by[s.d] = by[s.d] || []).push(s); });
    Object.keys(by).forEach(function (k) {
      var l = by[k], c = Math.max(2, Math.ceil(Math.sqrt(l.length * 1.25)));
      ds.push({ l: l, c: c, r: Math.ceil(l.length / c), top: Math.max.apply(0, l.map(function (s) { return s.up; })) });
    });
    ds.sort(function (a, b) { return b.top - a.top || b.l.length - a.l.length; });
    var rows = [], full = 0;
    ds.forEach(function (d) { full += d.c + 1; });
    ds.forEach(function (d) {
      var r = rows[rows.length - 1];
      if (!r || (r.w + d.c / 2 > full / shelves && rows.length < shelves)) rows.push(r = { d: [], w: 0, h: 0 });
      r.d.push(d); r.w += d.c + 0.9; r.h = Math.max(r.h, d.r);
    });
    var z = 0, all = [], slabs = [], spare = [];
    rows.forEach(function (r) {
      var x = -r.w / 2;
      r.d.forEach(function (d) {
        var z0 = z + (r.h - d.r) / 2, spots = [];
        for (var i = 0; i < d.c * d.r; i++) {
          var cx = i % d.c, cz = Math.floor(i / d.c);
          spots.push({ x: x + cx + 0.5, z: z0 + cz + 0.5, m: Math.pow(cx - (d.c - 1) / 2, 2) + Math.pow(cz - (d.r - 1) / 2, 2) });
        }
        spots.sort(function (a, b) { return a.m - b.m || a.x - b.x || a.z - b.z; });
        d.l.slice().sort(function (a, b) { return b.up - a.up || (a.s < b.s ? -1 : 1); }).forEach(function (s, i) {
          var k = 0; for (var j = 0; j < s.s.length; j++) k = (k * 31 + s.s.charCodeAt(j)) % 9973;
          s.x = spots[i].x; s.z = spots[i].z; s.k = hash(k);
          s.w = 0.56 + 0.16 * hash(k + 1); s.e = 0.56 + 0.16 * hash(k + 2);
          s.h = s.up ? 2.5 + 1.15 * Math.sqrt(s.up) : 0.7 + 1.5 * s.k * s.k;
          all.push(s);
        });
        spare = spare.concat(spots.slice(d.l.length));
        slabs.push({ x: x + d.c / 2, z: z0 + d.r / 2, w: d.c + 0.28, e: d.r + 0.28 });
        x += d.c + 0.9;
      });
      z += r.h + 0.9;
    });
    all.concat(slabs, spare).forEach(function (s) { s.z -= z / 2; });
    /* The visitor's own building stands only where the page has the box for
       its address, and in stage mode, where the caller names it. */
    var mine = !stage && !document.getElementById('watch-url') ? null : { s: '', n: 'Your app', mine: true, st: 5, up: 0, k: 0, x: rows[rows.length - 1].w * (slim ? 0.22 : 0.28), z: z / 2 + 1.05, w: 1.15, e: 1.15, h: 2, to: 2, say: '' };
    if (mine) all.push(mine);
    var r = Math.max(z, rows.reduce(function (m, r) { return Math.max(m, r.w); }, 0)) / 2;
    var on = landmarks(all, mine, r);
    if (mine) slabs.push({ x: mine.x, z: mine.z, w: 1.75, e: 1.75 });
    var seats = ranked(all.filter(function (s) { return s.sign; }));
    return { mine: mine, all: all, slabs: slabs, r: r, may: on, spare: spare, seats: seats, signs: seats, paid: [] };
  }
  /* The ones with a cell on the picture of signs come first, in its order, then
     others with a logo, the most used first. */
  function known(a, b) { return (b.cell > 0) - (a.cell > 0) || (a.cell > 0 ? a.cell - b.cell : b.logo - a.logo || b.up - a.up); }
  /* The host of this site keeps the fourth place, which a narrow frame has too. */
  var host = box.getAttribute('data-host') || '';
  function keeps(s) { return !!host && !!s && s.s === host; }
  function ranked(l) {
    l.sort(known);
    for (var i = 0; i < l.length; i++) if (keeps(l[i]) && l[i].logo) { l.splice(3, 0, l.splice(i, 1)[0]); break; }
    return l;
  }
  /* The towers with a sign stand apart from each other as the eye sees them,
     and each is tall enough that nothing before it hides its sign. A narrow
     frame has fewer signs, and larger ones beside its buildings. */
  var ANGLE = 0.62;
  function landmarks(all, mine, r) {
    var small = slim, room = W - words0, k = (small ? W / 2 : wide(room, high0)) / r;
    var size = (small ? W < 600 ? 44 : 56 : Math.max(44, 0.108 * wide(room, high0))) / k, gap = size * 0.2;
    var few = small ? 5 : room < 640 ? 5 : 10;
    var c = Math.cos(ANGLE), n = Math.sin(ANGLE), lean = Math.tan(small ? 0.42 : 0.42);
    function u(s) { return s.x * c - s.z * n; }
    function v(s) { return s.x * n + s.z * c; }
    var far = 0, back = 0, put = [];
    all.forEach(function (s) { far = Math.max(far, Math.abs(u(s))); back = Math.min(back, v(s)); });
    /* The part of the frame where a sign is seen whole: beside the words the city
       fades in, and past the end of the page it fades out. */
    var mid = (room - rim) / 2, lo = small ? -0.8 * far : ((rim ? 130 : 240) - mid) / k, hi = small ? 0.8 * far : (mid - 30) / k * 0.9 - size * 0.7;
    if (mine) mine.x += Math.max(0, lo + 0.6 - u(mine)) / c;
    var apart = mine ? [mine] : [];
    function able(o) { return o !== mine && put.indexOf(o) < 0 && u(o) > lo && u(o) < hi && v(o) > back * 0.62; }
    ranked(all.filter(function (s) { return s !== mine; })).slice(0, few).forEach(function (s) {
      var to = null, bd = -1;
      all.forEach(function (o) {
        if (!able(o)) return;
        var d = apart.reduce(function (m, q) { return Math.min(m, Math.hypot((u(o) - u(q)) * 1.25, (v(o) - v(q)) * lean * 1.2)); }, 99);
        if (!put.length) d = 99 - Math.hypot(u(o), v(o) - back * 0.3);
        if (d > bd) { bd = d; to = o; }
      });
      if (!to || bd < size * 1.2) return;
      trade(s, to, true);
      s.sign = size; s.gap = gap; s.w = s.e = 0.8; put.push(s); apart.push(s);
    });
    put.sort(function (a, b) { return v(b) - v(a); }).forEach(function (s) {
      s.h = Math.max(s.h, 3.6 + 1.2 * s.k);
      all.forEach(function (o) {
        if (o === s || v(o) <= v(s) || Math.abs(u(o) - u(s)) > (o.sign ? size * 1.25 : size * 0.6 + 0.45)) return;
        var top = o === mine ? 5.6 : o.sign ? o.h + gap + size * 1.15 : o.h + (o.h > 2.4 ? 0.9 : 0);
        s.h = Math.max(s.h, top - (v(o) - v(s)) * lean - gap * 0.6);
      });
    });
    return function (o) { return o !== mine && u(o) > lo && u(o) < hi && v(o) > back * 0.62; };
  }
  /* Two buildings change places. The plots look as they did: only who stands
     there is another. */
  function trade(a, b, low) {
    (low ? ['x', 'z', 'w', 'e'] : ['x', 'z', 'w', 'e', 'h', 'k', 'sign', 'gap']).forEach(function (k) { var was = a[k]; a[k] = b[k]; b[k] = was; });
  }
  /* The sponsors the page names, until their time is over. */
  function sponsors() {
    var d = stage ? null : document.getElementById('city-sponsor'), l = [];
    if (d) try { l = [].concat(JSON.parse(d.textContent)); } catch (e) { l = []; }
    return l.filter(function (s) { return s && s.t * 1000 > Date.now() && /^https:\/\//.test(s.u); });
  }
  /* The sponsors that are shown now, each with the tower of its own place, so
     that nobody moves when another one comes or goes. A narrow frame has one:
     whose turn it is, and at first any of them. */
  var turn = '', desk = null, stood = '';
  function key(p) { return (p.k || 0) + ' ' + p.u; }
  function places(n, l) {
    if (n < 9 && l.length > 1) {
      /* The logos of the others are there when their turn comes. */
      l.forEach(function (p) { pic({ sponsor: true, img: p.i }); });
      l = l.filter(function (p) { return key(p) === turn; }).concat(l[Math.floor(Math.random() * l.length)]).slice(0, 1);
    }
    if (n < 9 && l.length) turn = key(l[0]);
    var used = [];
    return l.slice(0, n < 9 ? 1 : 3).map(function (p) {
      var k = n < 9 ? 0 : p.k || 0;
      while (used.indexOf(k) >= 0) k = (k + 1) % 3;
      used.push(k);
      return { p: p, at: n > 8 && desk ? desk[k][0] : n - 1 - k };
    }).filter(function (q) { return q.at > 0; });
  }
  /* Which towers the three places have is settled once for a frame, as if all
     were taken: where each sign is seen whole beside the other two, and how
     high it has to stand for that. A service there stands as high. */
  function desks() {
    var was = [held, tower], homes;
    /* From the start each time: what was settled before would add to it. */
    desk = null;
    raise(); homes = city.seats.map(function (s) { return [s.x, s.z]; }); stood = homes.join();
    if (homes.length < 9 || W < 2) return;
    settle([0, 1, 2].map(function (k) { return { u: '', k: k }; }));
    fit(); clear();
    desk = city.paid.map(function (s) { for (var i = 0; i < homes.length; i++) if (homes[i][0] === s.x && homes[i][1] === s.z) return [i, s.h]; });
    held = was[0]; tower = was[1];
  }
  /* Who has the towers with a sign. Each is a service's by itself (its home).
     The sponsors have the last ones, a narrow frame one of them. In the others
     whatever has a problem comes first, as the page ranks it, in place of the
     least known of the healthy ones. Who has a place keeps it while the page
     is open, so that a second problem moves nobody. */
  var held = {}, tower = 0;
  function settle(l) {
    var home = city.seats, n = home.length, paid = places(n, l), out = [], i;
    if (n > 8 && desk && paid.length) desk.forEach(function (d) { home[d[0]].h = d[1]; });
    if (n !== tower) { held = {}; tower = n; }
    var bad = city.all.filter(function (s) { return s.need > 0 && s.logo; }).sort(function (a, b) { return a.need - b.need; });
    /* A host that is well has one of the places, so there is one fewer. */
    var room = n - paid.length, at = home.findIndex(keeps);
    bad = bad.slice(0, open(at) && bad.slice(0, room).indexOf(home[at]) < 0 ? room - 1 : room);
    function open(i) { return i >= 0 && i < n && !out[i] && !paid.some(function (q) { return q.at === i; }); }
    function free(s) { return out.indexOf(s) < 0; }
    bad.forEach(function (s) { if (open(held[s.s])) out[held[s.s]] = s; });
    bad.filter(free).forEach(function (s) { var at = home.indexOf(s); if (open(at)) out[at] = s; });
    bad.filter(free).forEach(function (s) { for (i = n - 1; i >= 0; i--) if (open(i) && !keeps(home[i])) { out[i] = s; return; } });
    /* Its own service again, unless that one has another place already. */
    for (i = 0; i < n; i++) if (open(i) && free(home[i])) out[i] = home[i];
    for (i = 0; i < n; i++) if (open(i)) out[i] = home.filter(free)[0];
    held = {};
    var now = home.slice();
    out.forEach(function (s, i) {
      if (bad.indexOf(s) >= 0) held[s.s] = i;
      if (s === now[i]) return;
      var at = now.indexOf(s); if (at >= 0) now[at] = now[i];
      trade(s, now[i]); now[i] = s;
    });
    city.signs = out.filter(Boolean); city.paid = [];
    paid.forEach(function (q, j) {
      var was = now[q.at], s = paying({ sponsor: true, say: 'Sponsor', st: 0, up: 0, k: 0, x: was.x, z: was.z, w: 0.56, e: 0.56, h: was.h, low: was.h, sign: was.sign, gap: was.gap }, q.p);
      /* The service that would stand here gets an empty plot. */
      var to = city.spare.shift();
      if (!to) { to = { x: -city.r - 1 - j * 1.2, z: 0 }; city.slabs.push({ x: to.x, z: 0, w: 1.1, e: 1.1 }); }
      was.x = to.x; was.z = to.z; was.w = was.e = 0.6; was.h = 0.7 + was.k * 0.6; was.sign = was.gap = 0;
      city.all.push(s); city.paid.push(s);
    });
    city.signs.concat(city.paid).forEach(function (s, i) { s.seat = i; });
  }
  function paying(s, p) { s.s = 'sponsor ' + key(p); s.n = p.n; s.url = p.u; s.img = p.i; return s; }
  /* Half the width of the city in the space beside the words. */
  function wide(room, high) { return Math.max(1, Math.min(room * 0.56, (high || H) * 0.6)); }
  function top(s) { return s.sign ? s.h + s.gap + s.sign : s.h; }

  /* ---------- the drawing ---------- */

  var BOXV = '#version 300 es\nprecision highp float;' +
    'layout(location=0) in vec3 p;layout(location=1) in vec3 n;layout(location=2) in vec4 a;layout(location=3) in vec4 b;' +
    'uniform mat4 m;uniform float t,up,r;uniform vec2 ev;out vec3 q;out vec3 o;out vec3 N;flat out vec4 B;out float far;out float back;' +
    'void main(){float d=length(a.xy)/r;float g=b.y>8.?1.:1.-pow(1.-clamp(t*1.25-d*.7,0.,1.),3.);' +
    'vec3 s=vec3(a.z,b.x*g,a.w);vec3 w=vec3(a.x,0.,a.y)+(p+vec3(0.,.5,0.))*s;' +
    'q=(p+vec3(0.,.5,0.))*s;o=s;N=n;B=b;far=length(w.xz)/r;back=-dot(w.xz,ev)/r;gl_Position=m*vec4(w.x,w.y*up,w.z,1.);}';
  var BOXF = '#version 300 es\nprecision highp float;in vec3 q;in vec3 o;in vec3 N;flat in vec4 B;in float far;in float back;out vec4 c;' +
    'uniform float t,dim,day,ngt;' +
    'float h(vec2 p){return fract(sin(dot(p,vec2(127.1,311.7)))*43758.5453);}' +
    'void main(){float st=B.y;bool bad=st>.5&&st<3.5;float lit=0.;' +
    'vec3 amb=st>1.5?vec3(.86,.2,.18):vec3(.93,.66,.2);vec3 k;' +
    /* Your app, not checked yet: a building of glass, drawn like a plan.
       Floor lines and a frame instead of windows, its edges lit, a band of
       light rising up it like the check that will read it, and a ring
       going out from its roof. */
    'if(st>4.5&&st<7.){vec2 e=.5*o.xz-abs(q.xz);float ey=min(q.y,o.y-q.y);float ex=abs(N.y)>.5?min(e.x,e.y):min(abs(N.x)>.5?e.y:e.x,ey);' +
    'float L=1.-smoothstep(.015,.05,ex);bool nt=ngt>.5||day<.5;' +
    'vec3 G=nt?vec3(.56,.93,.76):vec3(.16,.40,.28);vec3 F=nt?vec3(.10,.19,.16):vec3(.84,.92,.87);float g=0.,ring=0.;' +
    'if(abs(N.y)<.5){float W=abs(N.x)>.5?o.z:o.x;float u=(abs(N.x)>.5?q.z:q.x)/W+.5;vec2 gg=vec2(u*3.,q.y*2.2);vec2 fw=fwidth(gg);' +
    'vec2 d=min(fract(gg),1.-fract(gg))/max(fw,vec2(1e-4));g=max((1.-smoothstep(.5,1.5,d.y))*.6,(1.-smoothstep(.5,1.5,d.x))*.35);}' +
    'else{float r=length(q.xz)/(.5*min(o.x,o.z));float f=fract(t*.32);ring=(1.-smoothstep(0.,.09,abs(r-f)))*(1.-f)*step(r,1.);}' +
    'float y=q.y/o.y;float sc=exp(-pow((y-fract(t*.11)*1.2+.1)*10.,2.))*step(abs(N.y),.5);' +
    'float m=clamp(L+g+sc*.9+ring,0.,1.);float a=dim*(nt?.42+.58*m:.62+.38*m)*(N.y>.5?1.:N.z>.5?.92:.8);' +
    'c=vec4(mix(F,G,m)*a,a);return;}' +
    'if(st>7.5&&st<8.){c=vec4((day>.5?vec3(.52,.62,.56):vec3(.35,.55,.5))*(ngt>.5?.3:1.),1.)*dim;return;}' +
    /* the sponsor's tower: dark, with no window and no state, only its edges lit */
    'if(st>7.&&st<7.5){vec2 e=.5*o.xz-abs(q.xz);float ex=N.y>.5?min(e.x,e.y):min(abs(N.x)>.5?e.y:e.x,o.y-q.y);k=vec3(.085,.12,.13)*(N.y>.5?1.5:N.z>.5?1.25:.8)+vec3(.30,.35,.36)*smoothstep(.045,.02,ex)+vec3(.10,.24,.20)*exp(-q.y*2.4)*.6;}' +
    'else if(st>8.){k=N.y>.5?vec3(.085,.145,.155):vec3(.06,.105,.115);vec2 e=.5*o.xz-abs(q.xz);if(N.y>.5)k+=vec3(.10,.19,.17)*smoothstep(.07,.0,min(e.x,e.y));if(day>.5){k=N.y>.5?vec3(.87,.91,.88)+vec3(.1)*smoothstep(.07,.0,min(e.x,e.y)):vec3(.76,.83,.79);}}' +
    'else if(st>3.5){float g=fract((q.x+q.z+q.y)*3.2);vec2 e=.5*o.xz-abs(q.xz);k=vec3(.20,.235,.245)*(N.y>.5?1.25:N.z>.5?1.:.72)+vec3(.07)*smoothstep(.42,.5,g)*smoothstep(.58,.5,g);if(N.y>.5)k+=vec3(.12)*smoothstep(.07,.02,min(e.x,e.y));if(day>.5)k=vec3(.80,.84,.81)*(N.y>.5?1.08:N.z>.5?.95:.84);}' +
    'else if(N.y>.5){vec2 e=.5*o.xz-abs(q.xz);float rim=smoothstep(.07,.02,min(e.x,e.y));k=vec3(.115,.185,.19)+vec3(.10,.17,.155)*rim;if(bad)k=mix(k,amb,.35+.5*rim);if(day>.5){k=(ngt>.5?vec3(.173,.227,.192):vec3(.663,.827,.725))+vec3(.04)*rim;if(bad)k=ngt>.5?(st>1.5?vec3(.816,.341,.294):vec3(.902,.714,.282)):(st>1.5?vec3(.878,.471,.427):vec3(.925,.753,.40));}}' +
    'else{float side=N.x>.5?.0:N.x<-.5?.45:N.z>.5?1.:.2;k=mix(vec3(.055,.10,.11),vec3(.10,.165,.17),side);' +
    'k+=vec3(.10,.24,.20)*exp(-q.y*2.4);' +
    'float W=abs(N.x)>.5?o.z:o.x;float u=(abs(N.x)>.5?q.z:q.x)/W+.5;float nx=max(2.,floor(W*4.5));vec2 g=vec2(u*nx,q.y*3.8);vec2 f=fract(g),i=floor(g);' +
    'vec2 fw=fwidth(g);float aa=max(fw.x,fw.y);' +
    'float win=smoothstep(.2-aa,.2+aa,f.x)*smoothstep(.8+aa,.8-aa,f.x)*smoothstep(.26-aa,.26+aa,f.y)*smoothstep(.74+aa,.74-aa,f.y);' +
    'win=mix(win,.29,smoothstep(.45,1.1,aa));' +
    'if(q.y>o.y-.09||q.y<.05)win=0.;' +
    'float id=h(i+B.z*91.7+N.xz*13.);float row=h(vec2(i.y,B.z*37.));float on=bad?step(.95,id):step(row>.8?.08:.34,id);' +
    'float tw=1.;if(id>.9&&!bad)tw=.55+.45*sin(t*.5+id*60.);if(bad)tw=.55+.45*sin(t*2.+id*40.);' +
    'on=mix(on,bad?.07:.64,smoothstep(.5,1.3,aa));' +
    'vec3 warm=h(i.yx+B.z*7.)>.62?vec3(1.,.83,.55):vec3(.84,.89,1.);if(bad)warm=amb;' +
    'k+=warm*win*on*tw*(.75+.75*h(i+3.7))*smoothstep(.35,1.1,t-far*.8);' +
    'if(bad)k+=amb*.16*exp(-q.y*1.4);if(B.w>.5)k+=vec3(.10,.16,.14);' +
    /* Two flat tones per building, a lit face and a shaded one, a little
       darker at the foot, with a calm grid of set-in windows. Some are lit:
       pale by day and by night. Down is red, problems amber. */
    'if(day>.5){vec3 L=ngt>.5?vec3(.078,.227,.161):vec3(.18,.478,.333);vec3 S=ngt>.5?vec3(.055,.165,.118):vec3(.114,.341,.239);' +
    'if(bad){L=ngt>.5?(st>1.5?vec3(.722,.267,.231):vec3(.788,.541,.18)):(st>1.5?vec3(.816,.341,.294):vec3(.878,.643,.227));' +
    'S=ngt>.5?(st>1.5?vec3(.557,.165,.141):vec3(.604,.40,.094)):(st>1.5?vec3(.651,.231,.20):vec3(.725,.49,.11));}' +
    'k=mix(S,L,side)*(.9+.1*smoothstep(0.,.5,q.y));if(B.w>.5)k+=vec3(.04);' +
    'float on2=win*smoothstep(.35,1.1,t-far*.8);float lt=step(ngt>.5?.62:.72,id);' +
    'k=mix(k,k*(ngt>.5?.55:.72),win);' +
    'k=mix(k,ngt>.5?(bad?vec3(1.,.62,.5):vec3(.80,.93,.85)):(bad?vec3(1.,.86,.8):vec3(.90,.97,.93)),on2*lt*(ngt>.5?.9:.75));}}' +
    'float al=dim*(1.-(bad||B.w>.5?.15:.72)*smoothstep(-.1,.95,back));c=vec4(k*al,al);}';
  /* Light in the air: a pool on the ground and a beam over each problem. */
  var AIRV = '#version 300 es\nprecision highp float;layout(location=0) in vec2 p;layout(location=1) in vec4 a;layout(location=2) in vec4 b;' +
    'uniform mat4 m;uniform vec3 rt;out vec2 u;out vec3 col;flat out float kind;void main(){u=p;col=b.rgb;kind=a.w;vec3 w;' +
    'if(a.w<.5||(a.w>2.5&&a.w<3.5))w=vec3(a.x+p.x*b.a,.05,a.y+p.y*b.a);else if(a.w>.5&&a.w<1.5)w=vec3(a.x,a.z,a.y)+rt*p.x*.5+vec3(0.,(p.y*.5+.5)*b.a,0.);' +
    'else w=vec3(a.x,a.z,a.y)+rt*p.x*b.a+vec3(0.,p.y*b.a*(a.w>3.5?.55:1.),0.);gl_Position=m*vec4(w,1.);}';
  var AIRF = '#version 300 es\nprecision highp float;in vec2 u;in vec3 col;flat in float kind;uniform float pulse,day;out vec4 c;' +
    'void main(){float a;if(kind<.5){a=pow(max(0.,1.-length(u)),2.)*.5*pulse;}' +
    'else if(kind<1.5){float y=u.y*.5+.5;a=pow(max(0.,1.-abs(u.x)),2.4)*pow(1.-y,1.6)*.85*pulse;}' +
    'else if(kind<2.5)a=pow(max(0.,1.-length(u)),2.6)*.95*pulse;else a=pow(max(0.,1.-length(u)),1.6)*(kind<3.5?.75:.8);' +
    /* on a light ground the light of a problem is a tint, and all else a shadow */
    'if(day>.5){bool p=col.r>.6;vec3 k=p?col*vec3(.94,.80,.62):vec3(.10,.14,.15);a*=p?(kind<.5?.9:.62):kind>2.5?.16:0.;c=vec4(k*a,a);return;}c=vec4(col*a,0.);}';

  /* A sign: the logo as it is, a ring in the colour of the state round it, and
     the light of the ring on the air. It always faces the eye. */
  var SIGNV = '#version 300 es\nprecision highp float;layout(location=0) in vec2 p;layout(location=1) in vec4 a;layout(location=2) in vec4 b;' +
    'uniform mat4 m;uniform vec3 rt,up;out vec2 q;flat out vec4 B;void main(){q=p*1.1;B=b;gl_Position=m*vec4(a.xyz+(rt*q.x+up*q.y)*a.w,1.);}';
  var SIGNF = '#version 300 es\nprecision highp float;in vec2 q;flat in vec4 B;uniform sampler2D s;uniform float t,day;out vec4 c;' +
    'void main(){vec2 k=abs(q)-.28;float d=length(max(k,0.))+min(max(k.x,k.y),0.)-.22;float w=fwidth(d);' +
    'float on=smoothstep(0.,.5,t-.9-B.x*.09);vec2 u=clamp(vec2(q.x,-q.y)+.5,.012,.988);' +
    'vec3 logo=texture(s,vec2((mod(B.x,5.)+u.x)/5.,(floor(B.x/5.)+u.y)/2.)).rgb;' +
    'float sat=max(B.y,max(B.z,B.w))-min(B.y,min(B.z,B.w));float in1=smoothstep(w,-w,d),ring=smoothstep(w,-w,d-(sat>.4?.13:.06));' +
    /* the sponsor's: no ring, so no state, only light */
    'if(B.y<0.){c=vec4((logo*in1+vec3(.62,.70,.72)*exp(-max(d,0.)*9.)*.55*smoothstep(.6,.2,d)*(1.-in1))*on,in1*on);return;}' +
    'vec3 k3=mix(B.yzw,logo,in1);c=vec4(k3*ring*on,ring*on);}';

  function prog(v, f) {
    var p = gl.createProgram();
    [[gl.VERTEX_SHADER, v], [gl.FRAGMENT_SHADER, f]].forEach(function (s) {
      var o = gl.createShader(s[0]); gl.shaderSource(o, s[1]); gl.compileShader(o); gl.attachShader(p, o);
    });
    gl.linkProgram(p);
    if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw new Error('city');
    var u = {}, n = gl.getProgramParameter(p, gl.ACTIVE_UNIFORMS);
    for (var i = 0; i < n; i++) { var k = gl.getActiveUniform(p, i).name; u[k] = gl.getUniformLocation(p, k); }
    return { p: p, u: u };
  }
  function buffer(data, use) { var b = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.bufferData(gl.ARRAY_BUFFER, data, use || gl.STATIC_DRAW); return b; }
  function attr(i, n, stride, off, div) { gl.enableVertexAttribArray(i); gl.vertexAttribPointer(i, n, gl.FLOAT, false, stride, off); if (div) gl.vertexAttribDivisor(i, 1); }

  var boxes, air, sign, vBox, vAir, vSign, bInst, bAir, bSign;
  function build() {
    boxes = prog(BOXV, BOXF); air = prog(AIRV, AIRF); sign = prog(SIGNV, SIGNF);
    var q = [], F = [[0, 1, 0, 1, 0, 0, 0, 0, -1], [1, 0, 0, 0, 1, 0, 0, 0, 1], [-1, 0, 0, 0, 0, 1, 0, 1, 0], [0, 0, 1, 1, 0, 0, 0, 1, 0], [0, 0, -1, 0, 1, 0, 1, 0, 0]];
    F.forEach(function (f) {
      var n = f.slice(0, 3), a = f.slice(3, 6), b = f.slice(6, 9);
      [[-1, -1], [1, -1], [1, 1], [-1, -1], [1, 1], [-1, 1]].forEach(function (s) {
        for (var i = 0; i < 3; i++) q.push(0.5 * (n[i] + s[0] * a[i] + s[1] * b[i]));
        q.push(n[0], n[1], n[2]);
      });
    });
    vBox = gl.createVertexArray(); gl.bindVertexArray(vBox);
    buffer(new Float32Array(q)); attr(0, 3, 24, 0); attr(1, 3, 24, 12);
    bInst = buffer(new Float32Array(8), gl.DYNAMIC_DRAW); attr(2, 4, 32, 0, 1); attr(3, 4, 32, 16, 1);
    vAir = gl.createVertexArray(); gl.bindVertexArray(vAir);
    buffer(new Float32Array([-1, -1, 1, -1, 1, 1, -1, -1, 1, 1, -1, 1])); attr(0, 2, 8, 0);
    bAir = buffer(new Float32Array(8), gl.DYNAMIC_DRAW); attr(1, 4, 32, 0, 1); attr(2, 4, 32, 16, 1);
    vSign = gl.createVertexArray(); gl.bindVertexArray(vSign);
    buffer(new Float32Array([-1, -1, 1, -1, 1, 1, -1, -1, 1, 1, -1, 1])); attr(0, 2, 8, 0);
    bSign = buffer(new Float32Array(8), gl.DYNAMIC_DRAW); attr(1, 4, 32, 0, 1); attr(2, 4, 32, 16, 1);
    gl.bindVertexArray(null);
  }

  /* ---------- the logos ---------- */

  /* The signs of the frame are one sheet, five in a row, drawn again when
     somebody else gets a place. The ten best-known logos come as one picture;
     any other, and each of them where the site has switched one off, comes by
     itself. A sign lights when its picture is here, and nothing waits for it. */
  var CELL = 128, sheet = null, drawn = '', pics = {};
  function pic(s) {
    var from = !s.sponsor && s.cell > 0 && box.getAttribute('data-signs');
    if (from && pics[from] && pics[from].bad) from = '';
    var src = from || (s.sponsor ? s.img : file(s)), p = pics[src], n = s.cell - 1;
    if (!p) {
      p = pics[src] = { i: new Image() };
      p.i.onload = function () { p.ok = true; p.bad = 0; hang(); };
      p.i.onerror = function () { p.bad = (p.bad || 0) + 1; hang(); }; p.i.src = src;
    }
    return { p: p, x: from ? n % 5 * CELL : 0, y: from ? Math.floor(n / 5) * CELL : 0, w: from ? CELL : p.i.naturalWidth, h: from ? CELL : p.i.naturalHeight };
  }
  /* A logo that didn't come is asked for again, a few times, when the page
     brings news. Until it is here its service has a label like one with none. */
  function retry() { Object.keys(pics).forEach(function (k) { var p = pics[k]; if (p.bad && p.bad < 6 && !p.ok) p.i.src = k; }); }
  var texture = null;
  function hang(quiet) {
    var who = city.signs.concat(city.paid), c = document.createElement('canvas'), g = c.getContext('2d'), any = false;
    c.width = CELL * 5; c.height = CELL * 2; g.imageSmoothingQuality = 'high';
    who.forEach(function (s, i) {
      var p = s.sponsor || s.logo ? pic(s) : { p: {} }; s.here = !!p.p.ok; s.lost = !s.here && (!!p.p.bad || !(s.sponsor || s.logo));
      if (s.here) { any = true; g.drawImage(p.p.i, p.x, p.y, p.w, p.h, i % 5 * CELL, Math.floor(i / 5) * CELL, CELL, CELL); }
    });
    /* On a narrow frame a sponsor whose logo doesn't come gives the turn to one
       whose logo is here. */
    if (city.paid.length === 1 && city.seats.length < 9 && city.paid[0].lost && !then && (then = upcoming(sponsors()))) { swapped(); wake(); return; }
    var is = who.map(function (s) { return s.here ? s.s : ''; }).join();
    mark(); told();
    if (!any) { fill(); return; }
    if (is === drawn) { fill(); return; }
    sheet = c; drawn = is;
    if (gl && built) {
      if (texture) gl.deleteTexture(texture);
      gl.bindTexture(gl.TEXTURE_2D, texture = gl.createTexture());
      gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, c); gl.generateMipmap(gl.TEXTURE_2D);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR_MIPMAP_LINEAR);
    }
    fill(); if (!quiet) wake();
  }
  function file(s) { return (box.getAttribute('data-logos') || '/static/logos/') + s.s + '.webp'; }

  /* ---------- the services ---------- */

  var city = { all: [], slabs: [], signs: [], seats: [], paid: [], r: 1 }, nBox = 0, nAir = 0, nSign = 0, over = null, tags = box.querySelector('.city-tags');

  var LABELS = 3;
  var shelves = 3, given = [], frame0 = 0, slim0 = null, words0 = 0, high0 = 0;
  function made(n) { return plan(given.map(function (v) { return { s: v[0], n: v[1], d: v[2], up: v[3], st: BAD[v[4]] || (v[4] === 'ok' ? 0 : 4), say: v[5] || '', logo: v[6] > 0, cell: v[6] - 1, need: v[7] || 0 }; }), n); }
  /* A narrow frame gets the plan that fills it best. Only another width makes
     another plan: the towers stay where they are while the words beside them
     change, or make the frame a line higher. */
  function suit() {
    if (!given.length || slim === slim0 && Math.abs(W - frame0) < 8) return false;
    var best = 1e9; frame0 = W; slim0 = slim; words0 = edge; high0 = H; shelves = 3; desk = null;
    if (slim) for (var n = 2; n < 7; n++) { city = made(n); fit(); if (far[0] < best) { best = far[0]; shelves = n; } }
    return true;
  }
  /* The city of this frame, with every sign seen whole. */
  function raise() {
    city = made(shelves);
    if (W < 2) return;
    /* The words beside it may be wider now, or the frame a line higher. The
       towers stand as they did when the page opened. */
    var was = [edge, H]; edge = stage ? edge : words0; H = high0 || H;
    fit(); apart();
    edge = was[0]; H = was[1];
  }
  var timer = 0;
  function set(list) {
    given = list;
    var l = sponsors();
    raise();
    /* Another service on the list can mean other towers. */
    if (l.length && city.seats.length > 8 && (!desk || stood !== city.seats.map(function (s) { return [s.x, s.z]; }).join())) { desks(); raise(); }
    settle(l);
    /* A sponsor's time ends on the second, also when no news comes. */
    clearTimeout(timer);
    var ends = l.map(function (s) { return s.t * 1000 - Date.now(); }).sort(function (a, b) { return a - b; })[0];
    if (ends < 864e5) timer = setTimeout(read, ends + 500);
    if (over) { var was = over.s; over = null; city.all.forEach(function (s) { if (was && s.s === was) over = s; }); if (!over || tip.classList.contains('on')) hover(over); }
    fill();
    marked = '';
    if (W > 1) { fit(); clear(); retry(); hang(); } else mark();
    fill();
  }
  function plain(s) { return !s.sign || !!s.lost; }
  var marked = '';
  function mark() {
    var is = city.signs.concat(city.paid).map(function (s) { return s.lost ? 1 : 0; }).join('') + '.';
    if (is === marked) return;
    marked = is;
    /* On the page what the line beside it names has a light in the air and a
       label, and so have the worst of those that got no sign; alone, everything
       with a problem does. A light with no name, over somebody else's logo,
       would read as theirs. */
    var said = stage ? null : Array.prototype.map.call(document.querySelectorAll('.now [data-service]'), function (a) { return a.getAttribute('data-service'); });
    var left = city.all.filter(function (s) { return s.need > 0 && plain(s); }).sort(function (a, b) { return a.need - b.need; }).slice(0, LABELS);
    city.all.forEach(function (s) { s.lit = !said || said.indexOf(s.s) >= 0 || left.indexOf(s) >= 0; });
    tags.textContent = '';
    city.all.filter(function (s) { return s.st > 0 && s.st < 4 && s.lit; }).sort(function (a, b) { return plain(b) - plain(a) || b.st - a.st || b.up - a.up; }).slice(0, LABELS).forEach(function (s) {
      var a = document.createElement('a'); a.href = '/status/' + s.s; a.tabIndex = -1; a.className = 'st' + s.st; named(a, s, s.n);
      tags.appendChild(a); s.tag = a;
    });
    var m = city.mine;
    if (m) { if (!m.tag) { m.tag = document.createElement('b'); m.tag.className = 'mine'; } tags.appendChild(m.tag); }
    city.paid.forEach(function (s) { s.plate = document.createElement('b'); s.plate.className = 'sponsor'; s.plate.textContent = 'Sponsor'; tags.appendChild(s.plate); });
  }
  /* The words for whoever can't see the picture name the logos that are in it. */
  function told() {
    var el = box.querySelector('[data-signed]'), l = city.signs.filter(function (s) { return s.here; }).map(function (s) { return s.n; }), end = l.pop();
    if (el) el.textContent = end ? 'Their logos stand over ' + (l.length ? l.join(', ') + ' and ' : '') + end + '.' : '';
  }
  /* A name with its maker's logo before it, where there is one. */
  function named(el, s, text) {
    el.textContent = text;
    if (!s.logo) return;
    var i = new Image(); i.onerror = function () { i.remove(); }; i.src = file(s); i.alt = ''; i.width = i.height = 18; el.insertBefore(i, el.firstChild);
  }
  function read() {
    var d = document.getElementById('city-data');
    if (!d) return;
    try { set(JSON.parse(d.textContent)); } catch (e) { return; }
    if (tested) mine({ detail: tested }); else typed();
  }
  /* The visitor's own address, as typed: the building and the words to Claude take it. */
  function typed() {
    var i = document.getElementById('watch-url');
    name(i ? i.value.trim().replace(/^https?:\/\//i, '').replace(/\/.*$/, '').slice(0, 40) : '');
  }
  function name(v) {
    var m = city.mine;
    if (!m) return;
    m.n = v || 'Your app'; m.tag.textContent = m.n; m.to = v ? 4.6 : 2; m.st = 5; m.tag.className = 'mine';
    if (still.matches || calm) { m.h = m.to; fill(); }
  }
  /* The visitor's own building once it has been checked: lit, or with a light
     over it like any other. */
  function mine(e) {
    var m = city.mine, d = e.detail || {}, st = { up: 0, down: 3 }[d.state];
    if (!m) return;
    name(d.name); tested = st === undefined ? null : d;
    if (tested) { m.st = st; m.k = 0.72; m.to = 5.4; m.spot = 0; m.tag.textContent = m.n + (st ? ' is down' : ' is up'); m.tag.className = st ? 'mine st3' : 'mine up'; }
    if (still.matches || calm) m.h = m.to;
    fill(); wake();
  }
  var tested = null;
  function fill() {
    var a = [], l = [], g = [];
    /* No ground: the buildings stand on the page itself. The blocks' outlines
       (city.slabs) still frame the camera. */
    city.all.forEach(function (s) {
      function legs() { [-0.26, 0.26].forEach(function (k) { a.push(s.x + Math.cos(ANGLE) * k * s.sign, s.z - Math.sin(ANGLE) * k * s.sign, 0.06, 0.06, s.h + s.gap + 0.1, 7.9, 0, 0); }); }
      if (s.sponsor) {
        a.push(s.x, s.z, s.w, s.e, s.h, 7.2, 0, 0);
        if (!s.here) return;
        legs();
        g.push(s.x, s.h + s.gap + s.sign / 2, s.z, s.sign, s.seat, -1, fade, 0); l.push(s.x, s.z, 0, 3, 0.17, 0.18, 0.20, 1.6);
        return;
      }
      a.push(s.x, s.z, s.w, s.e, s.h, s.st, s.k, s === over || s.mine ? 1 : 0);
      /* one faint beam over a service the page names, or your own app */
      var c = RGB[s.st] || (s.mine && s.st === 0 ? [0.42, 0.75, 0.6] : 0);
      if (c) if (s.lit || s.mine) l.push(s.x, s.z, top(s), 1, c[0], c[1], c[2], s.mine ? 14 : 7.5);
      if (s.sign && s.here) {
        var o = RGB[s.st] || (s.st ? [0.55, 0.58, 0.56] : [0.62, 0.75, 0.66]), y = s.h + s.gap + s.sign / 2;
        legs();
        g.push(s.x, y, s.z, s.sign, s.seat, o[0], o[1], o[2]);
      } else if (s.h > 2.4 && s.st !== 5) { a.push(s.x, s.z, s.w * 0.62, s.e * 0.62, s.h + 0.42 + s.k * 0.5, s.st, s.k + 0.31, s === over ? 1 : 0); if (!sheet && s.k > 0.35) a.push(s.x, s.z, 0.05, 0.05, s.h + 1.5 + s.k, s.st === 0 ? 7.9 : s.st, 0, 0); }
    });
    if (flat) return;
    nBox = a.length / 8; nAir = l.length / 8; nSign = g.length / 8;
    gl.bindBuffer(gl.ARRAY_BUFFER, bInst); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(a), gl.DYNAMIC_DRAW);
    gl.bindBuffer(gl.ARRAY_BUFFER, bAir); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(l), gl.DYNAMIC_DRAW);
    gl.bindBuffer(gl.ARRAY_BUFFER, bSign); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(g), gl.DYNAMIC_DRAW);
  }

  /* ---------- the camera ---------- */

  var W = 1, H = 1, M = new Float32Array(16), right = [1, 0, 0], upward = [0, 1, 0], eye = [0, 0, 0], px = 0, py = 0, tx = 0, ty = 0, edge = 0, side = 0, rim = 0, slim = false;
  var FOV = 0.52, far = [1, 0, 0], foot = 1, seen0 = 1;
  /* On a wide screen the words end at `edge` and the page ends `side` before the
     frame does. The city stands in the middle between them, a little wider than
     that, and fades out over 72 pixels beside the words and over its rim, where
     no sign stands. On a narrow one it is the whole picture (slim), and fit()
     has found the distance where all of it is in view. */
  function aim(t) {
    var big = !slim, a = 0.62 + (big ? 0.13 : 0.07) * Math.sin(t * 0.09) + px * 0.10, e = 0.42 + py * 0.04;
    view(a, e);
  }
  function view(a, e) {
    if (slim) { look(a, e, far[0], far[1], far[2]); return; }
    var room = W - edge;
    look(a, e, city.r * H / (2 * Math.tan(FOV / 2) * wide(room)), (edge + (room - rim) / 2) / W * 2 - 1, -0.08);
  }
  function look(a, e, D, ox, oy) {
    eye = [Math.sin(a) * Math.cos(e) * D, Math.sin(e) * D, Math.cos(a) * Math.cos(e) * D];
    var f = [-eye[0] / D, -eye[1] / D, -eye[2] / D];
    right = [Math.cos(a), 0, -Math.sin(a)];
    var u = [right[1] * f[2] - right[2] * f[1], right[2] * f[0] - right[0] * f[2], right[0] * f[1] - right[1] * f[0]];
    upward = u;
    var s = 1 / Math.tan(FOV / 2), sx = s / (W / H), n = D * 0.2, z = D * 3, A = (z + n) / (n - z), B = 2 * z * n / (n - z);
    var V = [[right[0], u[0], -f[0]], [right[1], u[1], -f[1]], [right[2], u[2], -f[2]]];
    for (var i = 0; i < 3; i++) {
      var w = -V[i][2];
      M[i * 4] = sx * V[i][0] + ox * w; M[i * 4 + 1] = s * V[i][1] + oy * w; M[i * 4 + 2] = A * V[i][2]; M[i * 4 + 3] = w;
    }
    M[12] = ox * D; M[13] = oy * D; M[14] = -A * D + B; M[15] = D;
  }
  function fit() {
    if (!slim || !city.all.length) return;
    var D = city.r * 6, b;
    for (var i = 0; i < 6; i++) {
      look(0.62, 0.42, D, 0, 0); b = [1e9, 1e9, -1e9, -1e9];
      city.all.concat(city.slabs).forEach(function (s) {
        [-0.5, 0.5].forEach(function (x) { [-0.5, 0.5].forEach(function (z) {
          var p = at(s.x + x * (s.sign || s.w), s.h ? s.sign ? top(s) : s.h + (s.h > 2.4 ? 0.8 : 0) : 0, s.z + z * (s.sign || s.e));
          b = [Math.min(b[0], p[0]), Math.min(b[1], p[1]), Math.max(b[2], p[0]), Math.max(b[3], p[1])];
        }); });
      });
      if (i < 5) D *= Math.max((b[2] - b[0]) / (W - 24), (b[3] - b[1]) / (foot - 36));
    }
    far = [D, 1 - (b[0] + b[2]) / W, (b[1] + b[3] - foot) / H];
  }
  /* What the eye can come to see: the middle, and the four ends of what the
     camera's swing and a pointer do to it. Each is a matrix for at(). */
  function sights() {
    return [[0, 0], [-1, 1], [-1, -1], [1, 1], [1, -1]].map(function (d) { view(ANGLE + d[0] * (slim ? 0.12 : 0.18), (slim ? 0.5 : 0.42) + d[1] * 0.02); return M.slice(); });
  }
  /* A building in the frame: left, top, right, bottom and how far away. */
  function block(s, h) {
    var b = [1e9, 1e9, -1e9, -1e9, at(s.x, 0, s.z)[2]];
    [-0.5, 0.5].forEach(function (i) { [-0.5, 0.5].forEach(function (j) { [0, h].forEach(function (y) { var p = at(s.x + i * s.w, y, s.z + j * s.e); b = [Math.min(b[0], p[0]), Math.min(b[1], p[1]), Math.max(b[2], p[0]), Math.max(b[3], p[1]), b[4]]; }); }); });
    return b;
  }
  /* A sign with its ring, or with the word under it. */
  function board(s) {
    var q = spread(s), w = s.sponsor ? Math.max(0, 66 - q[2]) / 2 : 0, o = q[2] * 0.075;
    return [q[0] - Math.max(w, o), q[1] - o, q[0] + q[2] + Math.max(w, o), q[1] + q[2] + (s.sponsor ? 22 : o)];
  }
  function hit(a, b, m) { return a[0] < b[2] + m && b[0] < a[2] + m && a[1] < b[3] + m && b[1] < a[3] + m; }
  /* Is this sign seen whole from everywhere, and does its tower leave the signs
     of the others whole? */
  function whole(s, others, from) {
    return from.every(function (m) {
      M.set(m);
      var a = board(s), t = block(s, s.h);
      if (a[1] < 1 || a[0] < (slim ? 1 : edge + (rim && 72)) || a[2] > W - (rim || 1)) return false;
      if (others.some(function (o) { var b = board(o), k = block(o, o.h); return hit(a, b, rim ? 12 : 3) || hit(k[4] < t[4] ? k : t, k[4] < t[4] ? a : b, 0); })) return false;
      return !city.all.some(function (o) {
        if (o === s || o.sign || at(o.x, 0, o.z)[2] >= t[4]) return false;
        return hit(block(o, o.mine ? 5.6 : o.h + (o.h > 2.4 ? 0.9 : 0)), a, 0);
      });
    });
  }
  /* The lowest height at which that is so. */
  function tall(s, others, from) {
    var low = s.h;
    for (var i = 0; i < 16; i++) { s.h = low + s.sign * 0.12 * i; if (whole(s, others, from)) return true; }
    s.h = low;
    return false;
  }
  /* No sign may cover another, whoever stands there: the far ones look lower
     than their height says, so each is tried where it is seen. The nearest comes
     first. One that no height helps moves to the nearest building where it is
     seen, and where that is not enough all of them get a little smaller. */
  function apart() {
    var l = city.seats, was = l.map(function (s) { return s.h; }), all = city.all;
    function near(a, b) { return function (o, q) { return Math.hypot(o.x - a, o.z - b) - Math.hypot(q.x - a, q.z - b); }; }
    for (var k = 0; k < 6 && l.length; k++) {
      var from = sights(), done = [];
      M.set(from[0]);
      var ok = l.slice().sort(function (a, b) { return at(a.x, 0, a.z)[2] - at(b.x, 0, b.z)[2]; }).every(function (s) {
        var here = tall(s, done, from) || all.filter(function (o) { return !o.sign && city.may(o); }).sort(near(s.x, s.z)).some(function (o) {
          site(s, o);
          if (tall(s, done, from)) return true;
          site(s, o);
          return false;
        });
        done.push(s);
        return here;
      });
      /* Taller towers make the whole of a narrow frame smaller: look again. */
      if (slim) { fit(); from = sights(); ok = ok && l.every(function (s) { return whole(s, l.filter(function (o) { return o !== s; }), from); }); }
      if (ok) return;
      l.forEach(function (s, i) { s.h = was[i]; s.sign *= 0.93; s.gap *= 0.93; });
      fit();
    }
  }
  /* What the smoke test asks: from each of those views every sign, and every
     tower that could stand before one. */
  box.sights = function () {
    var was = M.slice(), l = sights().map(function (m) {
      M.set(m);
      return {
        signs: city.signs.concat(city.paid).map(function (s) { return { s: s.s, at: board(s), far: at(s.x, 0, s.z)[2] }; }),
        towers: city.all.map(function (s) { return { s: s.s, at: block(s, s.h) }; })
      };
    });
    M.set(was);
    return l;
  };
  function site(a, b) { ['x', 'z'].forEach(function (k) { var was = a[k]; a[k] = b[k]; b[k] = was; }); }
  /* The same for the sponsors, who come to a city that stands. And a sponsor's
     sign hides nothing that has a problem: a building with one that would stand
     behind it changes places with the nearest one that doesn't. */
  function clear() {
    if (!city.paid.length) return;
    var from = sights(), all = city.signs.concat(city.paid), front;
    function stands(s) { s.h = s.low; return tall(s, all.filter(function (o) { return o !== s; }), from); }
    /* Where no height will do, the sponsor and a service change towers. */
    city.paid.forEach(function (s) {
      if (stands(s)) return;
      function swap(o) { trade(s, o, true); [['w', 'w'], ['e', 'e'], ['low', 'h'], ['sign', 'sign'], ['gap', 'gap']].forEach(function (k) { var was = s[k[0]]; s[k[0]] = o[k[1]]; o[k[1]] = was; }); }
      for (var i = city.signs.length - 1; i >= 0; i--) { if (keeps(city.signs[i])) continue; swap(city.signs[i]); if (stands(s)) return; swap(city.signs[i]); }
      s.h = s.low + s.sign * 0.45;
    });
    front = from.map(function (m) { M.set(m); return city.paid.reduce(function (l, s) { var t = block(s, s.h); return l.concat([board(s).concat(0), t]); }, []); });
    function hidden(s) {
      return from.some(function (m, i) {
        M.set(m);
        var b = block(s, s.h + (s.h > 2.4 ? 0.8 : 0));
        return front[i].some(function (o) { return o[4] < b[4] && hit(o, b, 3); });
      });
    }
    city.all.forEach(function (s) {
      if (s.sign || s.mine || !(s.st > 0 && s.st < 4) || !hidden(s)) return;
      var to = null, bd = 1e9;
      city.all.forEach(function (o) {
        var d = Math.hypot(o.x - s.x, o.z - s.z);
        if (d < bd && !o.sign && !o.mine && !(o.st > 0 && o.st < 4) && !hidden(o)) { bd = d; to = o; }
      });
      if (to) trade(s, to);
    });
  }
  function at(x, y, z) {
    var w = M[3] * x + M[7] * y + M[11] * z + M[15];
    return [((M[0] * x + M[4] * y + M[8] * z + M[12]) / w * 0.5 + 0.5) * W, (0.5 - (M[1] * x + M[5] * y + M[9] * z + M[13]) / w * 0.5) * H, w];
  }

  /* The sponsors of a narrow frame take turns, each for as long: the sign goes
     dark, and lights with the next one's logo. Only while somebody can see it,
     and not under a finger. A still picture changes at once, and one that is
     still because the visitor asked for that doesn't change. */
  var TURN = 10000, FADE = 450, fade = 1, faded = 0, then = null;
  function pass() {
    var l = sponsors();
    if (city.paid.length !== 1 || city.seats.length > 8 || l.length < 2 || !seen || document.hidden || still.matches || then || (over && over.sponsor)) return;
    then = upcoming(l);
    if (!then) return;
    if (flat || calm) { swapped(); wake(); return; }
    faded = performance.now(); rest = Math.max(rest, faded + 3 * FADE);
    if (!id) id = requestAnimationFrame(frame);
  }
  /* The next one whose logo is here. */
  function upcoming(l) {
    for (var i = 0; i < l.length; i++) if (key(l[i]) === turn) break;
    for (var j = 1; j <= l.length; j++) { var p = l[(i + j) % l.length]; if (key(p) !== turn && pics[p.i] && pics[p.i].ok) return p; }
    return null;
  }
  function swapped() { turn = key(then); if (city.paid[0]) paying(city.paid[0], then); then = null; hang(true); }
  function dim() {
    var e = (performance.now() - faded) / FADE;
    if (e >= 1 && then) swapped();
    fade = e < 1 ? 1 - e : Math.min(1, e - 1);
    if (e >= 2) faded = 0;
    fill();
  }
  function draw(t) {
    aim(t);
    if (faded) dim();
    if (flat) { paint(); return; }
    var m = city.mine;
    if (m && Math.abs(m.to - m.h) > 0.01) { m.h += (m.to - m.h) * 0.14; fill(); }
    gl.viewport(0, 0, cv.width, cv.height);
    gl.clearColor(0, 0, 0, 0); gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
    gl.enable(gl.DEPTH_TEST); gl.enable(gl.BLEND); gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA);
    gl.useProgram(boxes.p); gl.uniformMatrix4fv(boxes.u.m, false, M); gl.uniform1f(boxes.u.t, t); gl.uniform1f(boxes.u.r, city.r); gl.uniform1f(boxes.u.day, 1); gl.uniform1f(boxes.u.ngt, day ? 0 : 1); var el = Math.hypot(eye[0], eye[2]) || 1; gl.uniform2f(boxes.u.ev, eye[0] / el, eye[2] / el);
    gl.bindVertexArray(vBox);
    gl.uniform1f(boxes.u.up, 1); gl.uniform1f(boxes.u.dim, 1); gl.drawArraysInstanced(gl.TRIANGLES, 0, 30, nBox);
    if (nAir) {
      gl.useProgram(air.p); gl.uniformMatrix4fv(air.u.m, false, M); gl.uniform3fv(air.u.rt, right);
      gl.uniform1f(air.u.pulse, Math.min(1, Math.max(0, t - 0.7) * 1.4) * 0.3);
      gl.depthMask(false); gl.blendFunc(gl.ONE, gl.ONE); gl.bindVertexArray(vAir);
      gl.drawArraysInstanced(gl.TRIANGLES, 0, 6, nAir); gl.depthMask(true);
    }
    if (nSign) {
      gl.useProgram(sign.p); gl.uniformMatrix4fv(sign.u.m, false, M); gl.uniform3fv(sign.u.rt, right); gl.uniform3fv(sign.u.up, upward); gl.uniform1f(sign.u.t, t); gl.uniform1f(sign.u.day, 1);
      gl.depthMask(false); gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA); gl.bindVertexArray(vSign);
      gl.drawArraysInstanced(gl.TRIANGLES, 0, 6, nSign); gl.depthMask(true);
    }
    gl.bindVertexArray(null);
    if (!box.hasAttribute('data-on')) box.setAttribute('data-on', '');
    label();
    if (over && !stage) point();
  }

  /* The same city without a graphics card: each building's three sides, the
     far ones first, in the colours the shaders have. */
  var AMB = { 1: '237,168,51', 2: '219,51,46', 3: '219,51,46' };
  function paint() {
    var g = flat, k = cv.width / W;
    g.setTransform(k, 0, 0, k, 0, 0); g.clearRect(0, 0, W, H);
    function side(p, fill, line) {
      g.beginPath(); p.forEach(function (q, i) { g[i ? 'lineTo' : 'moveTo'](q[0], q[1]); }); g.closePath();
      if (fill) { g.fillStyle = fill; g.fill(); }
      if (line) { g.strokeStyle = line; g.stroke(); }
    }
    function body(s, y0, y1, m) {
      var w = s.w * m / 2, e = s.e * m / 2, bad = AMB[s.st], c = function (x, y, z) { return at(s.x + x * w, y, s.z + z * e); };
      var top = [c(-1, y1, -1), c(1, y1, -1), c(1, y1, 1), c(-1, y1, 1)];
      var east = [c(1, y0, 1), c(1, y0, -1), c(1, y1, -1), c(1, y1, 1)], south = [c(-1, y0, 1), c(1, y0, 1), c(1, y1, 1), c(-1, y1, 1)];
      if (s.st === 5) { g.lineWidth = 1.5; var ed = day ? '#436b54' : '#4d6b5c'; side(east, day ? '#617f6f' : '#283c32', ed); side(south, day ? '#7aa88f' : '#324b3e', ed); side(top, day ? '#8db59f' : '#3a5648', ed); return; }
      if (s.sponsor) { side(east, '#141f22'); side(south, '#1f2c2f', 'rgba(150,172,170,.55)'); side(top, '#36474a', 'rgba(150,172,170,.55)'); return; }
      if (s.st === 4) { side(east, day ? '#c3cbc5' : '#2a302c'); side(south, day ? '#d3dad5' : '#323a35'); side(top, day ? '#e4e9e5' : '#3b443e'); return; }
      var red = s.st > 1, tone = day ? (bad ? (red ? ['#a63b33', '#d0574b', '#e0786d'] : ['#b97d1c', '#e0a43a', '#ecc066']) : ['#1d573d', '#2e7a55', '#a9d3b9'])
        : (bad ? (red ? ['#8e2a24', '#b8443b', '#d0574b'] : ['#9a6618', '#c98a2e', '#e6b648']) : ['#0e2a1e', '#143a29', '#2c3a31']);
      side(east, tone[0]); side(south, tone[1]); side(top, tone[2]);
      if (day || bad) { if (s === over) { g.lineWidth = 1.5; [east, south, top].forEach(function (p) { side(p, '', '#f1f8f5'); }); } return; }
      [[south, s.w, 7]].forEach(function (f) {
        var p = f[0], nx = Math.max(3, Math.floor(f[1] * m * 6)), ny = Math.max(1, Math.floor((y1 - y0) * 4.6)), warm = [];
        for (var i = 0; i < nx; i++) for (var j = 0; j < ny; j++) {
          var r = hash(i * 13.7 + j * 57.3 + s.k * 911 + f[2]);
          if (r < 0.88) continue;
          var u = (i + 0.5) / nx, v = (j + 0.5) / ny, bx = p[0][0] + (p[1][0] - p[0][0]) * u, by = p[0][1] + (p[1][1] - p[0][1]) * u;
          var tx = p[3][0] + (p[2][0] - p[3][0]) * u, ty = p[3][1] + (p[2][1] - p[3][1]) * u;
          warm.push([bx + (tx - bx) * v, by + (ty - by) * v]);
        }
        var ww = Math.max(0.8, Math.abs(p[1][0] - p[0][0]) / nx * 0.55), hh = Math.max(0.9, Math.abs(p[3][1] - p[0][1]) / ny * 0.5);
        g.fillStyle = 'rgba(214,238,223,.55)'; warm.forEach(function (q) { g.fillRect(q[0] - ww / 2, q[1] - hh / 2, ww, hh); });
      });
      if (s === over) { g.lineWidth = 1.5; [east, south, top].forEach(function (p) { side(p, '', '#f1f8f5'); }); }
    }
    /* The sponsor's, with soft light round it. */
    function hoard(s) {
      var q = spread(s), w = q[2];
      g.fillStyle = day ? 'rgba(67,107,84,.6)' : 'rgba(158,191,168,.5)'; g.fillRect(q[0] + w * 0.22, q[1] + w, 2, w * 0.24); g.fillRect(q[0] + w * 0.75, q[1] + w, 2, w * 0.24);
      g.save(); g.shadowColor = day ? 'rgba(20,23,26,.25)' : 'rgba(215,220,228,.55)'; g.shadowBlur = w * 0.35; g.fillStyle = '#fff'; g.beginPath(); g.roundRect(q[0], q[1], w, w, w * 0.22); g.fill(); g.restore();
      g.save(); g.beginPath(); g.roundRect(q[0], q[1], w, w, w * 0.22); g.clip(); logo(s, q); g.restore();
    }
    function board(s) {
      var q = spread(s), w = q[2], c = AMB[s.st] || (s.st ? '140,148,143' : '158,191,168'), d = w * (AMB[s.st] ? 0.13 : 0.06);
      g.fillStyle = 'rgba(' + c + ',.5)'; g.fillRect(q[0] + w * 0.22, q[1] + w, 2, w * 0.24); g.fillRect(q[0] + w * 0.75, q[1] + w, 2, w * 0.24);
      g.save(); g.fillStyle = 'rgb(' + c + ')'; g.beginPath(); g.roundRect(q[0] - d, q[1] - d, w + 2 * d, w + 2 * d, w * 0.28); g.fill(); g.restore();
      g.save(); g.beginPath(); g.roundRect(q[0], q[1], w, w, w * 0.22); g.clip(); logo(s, q); g.restore();
    }
    function logo(s, q) { g.drawImage(sheet, s.seat % 5 * CELL, Math.floor(s.seat / 5) * CELL, CELL, CELL, q[0], q[1], q[2], q[2]); }
    g.lineWidth = 1;
    city.all.slice().sort(function (a, b) { return at(b.x, 0, b.z)[2] - at(a.x, 0, a.z)[2]; }).forEach(function (s) {
      body(s, 0, s.h, 1);
      if (!(s.sign && s.here) && !s.sponsor && s.h > 2.4 && s.st !== 5) body(s, s.h, s.h + 0.42 + s.k * 0.5, 0.62);
    });
    /* the faint beam over a named service, as the shaders draw it */
    city.all.forEach(function (s) {
      var c = AMB[s.st] || (s.mine && s.st === 0 ? '107,191,153' : 0);
      if (!c) return;
      var p = at(s.x, top(s), s.z), q = at(s.x, top(s) + 6, s.z), w = Math.max(5, (p[1] - q[1]) * 0.09), l;
      if (s.lit || s.mine) { l = g.createLinearGradient(0, p[1], 0, q[1]); l.addColorStop(0, 'rgba(' + c + ',.35)'); l.addColorStop(1, 'rgba(' + c + ',0)'); g.fillStyle = l; g.fillRect(p[0] - w / 2, q[1], w, p[1] - q[1]); }
    });
    /* The signs last: nothing stands before one. */
    city.signs.concat(city.paid).forEach(function (s) { if (s.here) (s.sponsor ? hoard : board)(s); });
    box.setAttribute('data-on', '');
    label();
    if (over) point();
  }

  /* Where a sign is in the frame: left, top and side, in pixels. */
  function spread(s) {
    var p = at(s.x, s.h + s.gap + s.sign / 2, s.z), w = s.sign * H / (2 * Math.tan(FOV / 2) * p[2]);
    return [p[0] - w / 2, p[1] - w / 2, w];
  }

  /* A label stands beside its building where nothing else does, in the place
     it had if that is still free, and last on the tower under its own sign.
     With no free place it is left out: the
     words beside the picture have it. */
  var SPOTS = [[0, -36, 0.5], [12, -44, 0], [-12, -44, 1], [0, -64, 0.5], [18, -12, 0], [-18, -12, 1], [12, 14, 0], [-12, 14, 1], [12, -80, 0], [-12, -80, 1]];
  function label() {
    var used = sheet ? city.signs.map(function (s) { var q = spread(s); return [q[0], q[1], q[2], q[2]]; }) : [], lo = slim ? 6 : edge + 12;
    /* A sponsor's sign and its word take a place too. */
    city.paid.forEach(function (s) {
      var q = spread(s), on = s.here, w = s.plate.offsetWidth, h = s.plate.offsetHeight;
      s.plate.style.visibility = on ? '' : 'hidden';
      if (!on) return;
      s.plate.style.transform = 'translate(' + Math.round(q[0] + (q[2] - w) / 2) + 'px,' + Math.round(q[1] + q[2] + 3) + 'px)';
      used.push([Math.min(q[0], q[0] + (q[2] - w) / 2), q[1], Math.max(w, q[2]), q[2] + h + 3]);
    });
    city.all.filter(function (s) { return s.tag; }).sort(function (a, b) { return !!a.mine - !!b.mine || !!a.sign - !!b.sign || b.st - a.st || b.up - a.up; }).forEach(function (s) {
      var p = at(s.x, top(s) + (s.sign ? 0 : 0.5), s.z), w = s.tag.offsetWidth, h = s.tag.offsetHeight, got = null;
      /* Above the phone's bar where there is a place, else anywhere in the frame. */
      [seen0, H].some(function (end) {
        return [s.spot || 0].concat(SPOTS.map(function (o, i) { return i; }), s.sign ? SPOTS.length : []).some(function (i) {
          var o = SPOTS[i] || [0, spread(s)[2] * 1.12 + 6, 0.5], x = Math.max(lo, Math.min(W - w - (side || 6), p[0] + o[0] - w * o[2])), y = Math.max(4, p[1] + o[1]);
          if (y + h > end - 4) return false;
          if (used.some(function (u) { return x < u[0] + u[2] + 6 && u[0] < x + w + 6 && y < u[1] + u[3] + 5 && u[1] < y + h + 5; })) return false;
          s.spot = i; got = [x, y, w, h];
          return true;
        });
      });
      s.tag.style.visibility = got ? '' : 'hidden';
      if (!got) return;
      used.push(got);
      s.tag.style.transform = 'translate(' + Math.round(got[0]) + 'px,' + Math.round(got[1]) + 'px)';
    });
  }

  /* ---------- the clock: it runs while it is seen, and rests when nobody moves ---------- */

  var t0 = 0, last = 0, seen = true, id = 0, rest = 0, from = 0, ticks = 0, built = false;
  var REST = 24000, SPAN = 1600, ENOUGH = 40;
  function frame(now) {
    id = 0;
    if (!seen || document.hidden) { from = 0; return; }
    if (now - last > 31) {
      last = now; px += (tx - px) * 0.08; py += (ty - py) * 0.08;
      draw((now - t0) / 1000);
    }
    /* Fewer than 25 turns a second, and scrolling would stutter too: this
       device keeps the picture and is spared the rest. */
    if (!from) { from = now; ticks = 0; } else if (++ticks && now - from > SPAN) {
      if (ticks < ENOUGH) { calm = true; if (then) swapped(); faded = 0; fade = 1; size(); return; }
      from = 0;
    }
    if (now < rest) id = requestAnimationFrame(frame); else from = 0;
  }
  function once() { id = 0; if (city.mine) city.mine.h = city.mine.to; draw(60); }
  /* Before the city is built there is nothing to draw: start() wakes it. */
  function wake() {
    if (stage || !built) return;
    if (still.matches || calm) { if (!id) id = requestAnimationFrame(once); return; }
    rest = performance.now() + REST;
    if (!id) id = requestAnimationFrame(frame);
  }
  function size() {
    var r = box.getBoundingClientRect(), k = stage ? 1 : Math.min(devicePixelRatio || 1, calm ? 1 : r.width < 900 ? 2 : 1.6);
    W = Math.max(1, r.width); H = Math.max(1, r.height);
    var words = !stage && document.querySelector('.first-text'), q = words && words.getBoundingClientRect(), above = q && q.bottom <= r.top + 40;
    edge = q && !above ? q.right - r.left : 0;
    side = q && !above ? q.left - r.left : 0;
    rim = side && Math.max(72, side); /* as --rim in look.css */
    /* A narrow frame, or one under the words and not beside them. */
    slim = W < 900 || !!above;
    /* On a phone the bar at the foot of the screen (its height, and the
       safe area under it) covers the end of the frame on the first screen.
       The city is fitted into what is left of the frame above it, unless that
       is so little that it would be a strip: then into most of the frame. */
    var bar = !stage && slim && document.querySelector('.bar'), b = bar && getComputedStyle(bar).position === 'fixed' && bar.getBoundingClientRect();
    seen0 = b && b.height ? Math.min(H, b.top - (r.top + (window.scrollY || 0))) : H;
    foot = seen0 >= H || seen0 < H * 0.4 ? H : Math.max(seen0 - 8, Math.min(H, Math.max(240, H * 0.62)));
    if (seen0 < 40) seen0 = H;
    if (!stage && suit()) read();
    fit(); clear(); fill();
    cv.width = Math.round(W * k); cv.height = Math.round(H * k); wake();
  }

  /* ---------- the pointer, the finger and the keys ---------- */

  /* The tip is a link of its own: it names the building picked and leads to
     its page, so it is what the keyboard and a screen reader have. */
  var tip = box.querySelector('.city-tip'), live = box.querySelector('[aria-live]');
  function pick(x, y, near) {
    var best = null, bd = 1e9;
    city.signs.concat(city.paid).filter(function (s) { return s.here; }).forEach(function (s) { var q = spread(s); if (x > q[0] - 4 && x < q[0] + q[2] + 4 && y > q[1] - 4 && y < q[1] + q[2] + 4) best = s; });
    if (best) return best;
    city.all.forEach(function (s) {
      if (s.mine || s.sponsor) return;
      var a = at(s.x, 0, s.z), b = at(s.x, s.h, s.z), w = Math.abs(at(s.x + right[0] * 0.42, 0, s.z + right[2] * 0.42)[0] - a[0]);
      if (x > a[0] - w && x < a[0] + w && y > b[1] - w * 0.5 && y < a[1] + w * 0.4 && a[2] < bd) { bd = a[2]; best = s; }
    });
    if (!best && near) {
      bd = near;
      city.all.forEach(function (s) {
        if (s.mine || s.sponsor) return;
        var p = at(s.x, s.h / 2, s.z), d = Math.hypot(p[0] - x, p[1] - y);
        if (d < bd) { bd = d; best = s; }
      });
    }
    return best;
  }
  function hover(s) {
    if (s !== over) { over = s; fill(); }
    cv.style.cursor = s ? 'pointer' : '';
    tip.classList.toggle('on', !!s);
    if (!s) return;
    var is = s.n + ' · ' + s.say + (keeps(s) ? ' · hosts this site' : ''); if (tip.dataset.s !== s.s || tip.textContent !== is) named(tip, s, is); tip.dataset.s = s.s; tip.href = s.sponsor ? s.url : '/status/' + s.s;
    if (s.sponsor) { tip.target = '_blank'; tip.rel = 'sponsored noopener'; } else { tip.removeAttribute('target'); tip.removeAttribute('rel'); }
    point();
  }
  function point() {
    var p = at(over.x, sheet ? top(over) : over.h, over.z), w = tip.offsetWidth;
    tip.style.transform = 'translate(' + Math.round(Math.max(8, Math.min(W - w - (side || 8), p[0] - w / 2))) + 'px,' + Math.round(Math.max(4, p[1] - 40)) + 'px)';
  }
  function first() {
    return city.all.filter(function (s) { return !s.mine && !s.sponsor; }).sort(function (a, b) { return (b.st % 4) - (a.st % 4) || b.up - a.up; })[0];
  }
  /* The next building in a direction, as the eye sees it. */
  function next(dx, dy) {
    var o = at(over.x, over.h / 2, over.z), best = null, bd = 1e9;
    city.all.forEach(function (s) {
      if (s === over || s.mine) return;
      var p = at(s.x, s.h / 2, s.z), x = p[0] - o[0], y = p[1] - o[1], on = x * dx + y * dy, off = Math.abs(x * dy) + Math.abs(y * dx);
      if (on > 2 && on + off * 2.5 < bd) { bd = on + off * 2.5; best = s; }
    });
    return best;
  }
  function start() {
    try { if (gl) build(); } catch (e) { box.setAttribute('data-off', ''); return; }
    built = true;
    if (stage) return;
    read(); t0 = performance.now(); size();
    setInterval(pass, TURN);
    new ResizeObserver(size).observe(box);
    new IntersectionObserver(function (l) { seen = l[0].isIntersecting; if (seen) wake(); }).observe(box);
  }
  if (stage) {
    start();
    return { set: function (list) { size(); set(list); name(); size(); }, name: name, size: size, draw: draw, signs: function () { return !!sheet && city.signs.every(function (s) { return s.here || s.lost; }); } };
  }

  var KEYS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }, finger = false;
  cv.addEventListener('pointerdown', function (e) { finger = e.pointerType === 'touch'; });
  cv.addEventListener('pointermove', function (e) {
    if (e.pointerType === 'touch') return;
    var r = cv.getBoundingClientRect(), was = over; tx = (e.clientX - r.left) / W - 0.5; ty = (e.clientY - r.top) / H - 0.5;
    hover(pick(e.clientX - r.left, e.clientY - r.top)); if (!calm || was !== over) wake();
  });
  cv.addEventListener('pointerleave', function () { tx = ty = 0; if (!finger) hover(null); wake(); });
  /* A press opens the service. A finger is wider than a building, so it
     names one first, and a press on the name or the same building opens it. */
  cv.addEventListener('click', function (e) {
    var r = cv.getBoundingClientRect(), was = over, s = pick(e.clientX - r.left, e.clientY - r.top, finger ? 24 : 0);
    /* The sponsor's sign is wider than a finger: one press opens its site, by
       the link that says whose it is. */
    if (s && s.sponsor) { hover(s); tip.click(); if (finger) hover(null); }
    else if (s && (!finger || s === was)) location.href = '/status/' + s.s;
    else { hover(s); wake(); }
  });
  tip.addEventListener('focus', function () { hover(over || first()); wake(); });
  tip.addEventListener('blur', function () { hover(null); wake(); });
  tip.addEventListener('keydown', function (e) {
    var k = KEYS[e.key], s = k && over && next(k[0], k[1]);
    if (!k) return;
    e.preventDefault();
    if (s) { hover(s); live.textContent = tip.textContent; wake(); }
  });
  document.addEventListener('input', function (e) { if (e.target.id === 'watch-url') { typed(); wake(); } });
  cv.addEventListener('webglcontextlost', function (e) { e.preventDefault(); box.setAttribute('data-off', ''); seen = false; });
  document.addEventListener('opensi:mine', mine);
  document.addEventListener('visibilitychange', function () { from = 0; if (!document.hidden) wake(); });
  /* A change of theme changes the light: the device's, or the one picked. */
  function relight() { if (sky()) { if (stage) return; if (id) cancelAnimationFrame(id); id = 0; wake(); } }
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', relight);
  new MutationObserver(relight).observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
  document.addEventListener('htmx:afterSwap', function () { read(); wake(); });
  /* A service named in the line of now lights its building. */
  document.addEventListener('pointerover', function (e) {
    var a = e.target.closest && e.target.closest('.now [data-service]');
    if (!a) return;
    var s = city.all.filter(function (v) { return v.s === a.getAttribute('data-service'); })[0];
    if (s && s !== over) { over = s; fill(); wake(); }
  });
  (window.requestIdleCallback || setTimeout)(start, { timeout: 1200 });
};
if (document.getElementById('city')) window.openSICity(document.getElementById('city'));
