package web

import (
	"bytes"
	"cmp"
	"embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	"golang.org/x/image/webp"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The share image is the picture a chat or a social site shows with a link to
// us: 1200x630, in the site's own fonts and colours. Most people see it about
// 300 pixels wide, on a phone, so it says few things and says them large: what
// the page is about, and how that is now. A site can keep a picture for days:
// the hour in its corner says when it was true.
const (
	shareWidth, shareHeight = 1200, 630

	// Everything keeps to one margin, left and right.
	shareLeft  = 72
	shareRight = shareWidth - 72

	shareTextMax = shareRight - shareLeft
)

//go:embed sharefonts/*.ttf
var shareFontFiles embed.FS

// shareFonts are the site's heading and text fonts, at the one weight each that
// the image uses.
var shareFonts = sync.OnceValues(func() (heading, body *opentype.Font) {
	read := func(name string) *opentype.Font {
		b, err := shareFontFiles.ReadFile("sharefonts/" + name)
		if err != nil {
			panic(err)
		}

		f, err := opentype.Parse(b)
		if err != nil {
			panic(err)
		}

		return f
	}

	return read("outfit-500.ttf"), read("dmsans-500.ttf")
})

// The light colours of look.css.
const (
	shareGround = "#ffffff"
	shareInk    = "#101c1f"
	shareSub    = "#52635f"
	shareEdge   = "#e2e9e7"
)

// shareStatus is the colours of a status in look.css: the shape, and the
// ground and the words of its pill.
var shareStatus = map[status.Status]struct{ Shape, Ground, Words string }{
	status.Operational: {"#1f9d6b", "#e2f4eb", "#13583d"},
	status.Degraded:    {"#c07c05", "#fdf0d2", "#704806"},
	status.Partial:     {"#dd6424", "#fde6d8", "#84350c"},
	status.Major:       {"#cc3535", "#fbe1e1", "#862020"},
	status.NoData:      {"#82918d", "#edf1f0", "#52635f"},
}

// Share is what a share image says.
type Share struct {
	// Name and Logo are the service the page is about, above or in place of
	// the Title. Logo is the name of a logo file, or "".
	Name, Logo string
	// Title is the headline, in up to three lines.
	Title string
	// State is the answer, in a pill of the colour of Status.
	State  string
	Status status.Status
	// Line says a little more under the state, or "".
	Line string
	// Logos are the services the site shows, those with a problem first.
	Logos []ShareLogo
	// At is when all this was so.
	At time.Time
}

// ShareLogo is one of the row of logos.
type ShareLogo struct {
	Name   string
	Status status.Status
}

// share points the page at the share image called name (see shareOf). alt is
// the image in words. A site that has shown a link keeps its picture for as
// long as the address is the same, so the address changes with the status and
// with the hour.
func (p *Page) share(name, alt string, st status.Status) {
	p.OG = p.Base + "/og/" + name + ".png?v=" + p.Now.Format("2006010215") + "-" + st.Slug()
	p.OGAlt = alt
}

// SocialTitle is the title in a chat or a feed. The name of the site stands
// beside it there, so the end that names us is left out.
func (p *Page) SocialTitle() string {
	for _, tail := range append(tails, shortTail) {
		if t, ok := strings.CutSuffix(p.Title, tail); ok {
			return t
		}
	}

	return p.Title
}

// SocialDesc is the line under it.
func (p *Page) SocialDesc() string { return cmp.Or(p.ShareDesc, p.Desc) }

// ShareSize is the width and the height of a share image, "" for a picture of
// its own that a page has.
func (p *Page) ShareSize() []int {
	if !strings.HasPrefix(p.OG, p.Base+"/og/") {
		return nil
	}

	return []int{shareWidth, shareHeight}
}

func hexColor(s string) color.RGBA {
	var r, g, b uint8

	_, _ = fmt.Sscanf(s, "#%02x%02x%02x", &r, &g, &b)

	return color.RGBA{r, g, b, 255}
}

// --- text --------------------------------------------------------------------

// lettering is a font at a size, set as tight as the site sets it.
type lettering struct {
	face  font.Face
	track fixed.Int26_6
	font  *opentype.Font
}

func lettersOf(f *opentype.Font, size, tracking float64) lettering {
	fc, _ := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})

	return lettering{face: fc, track: fixed.Int26_6(size * tracking * 64), font: f}
}

// each calls at with every letter of s and its place, and returns how far s
// runs.
func (l lettering) each(s string, at func(r rune, x fixed.Int26_6)) fixed.Int26_6 {
	var x fixed.Int26_6

	prev := rune(-1)

	for _, r := range s {
		if prev >= 0 {
			x += l.face.Kern(prev, r) + l.track
		}

		if at != nil {
			at(r, x)
		}

		adv, _ := l.face.GlyphAdvance(r)
		x += adv
		prev = r
	}

	return x
}

func (l lettering) width(s string) int { return l.each(s, nil).Ceil() }

func (l lettering) draw(img draw.Image, x, y int, c color.Color, s string) {
	d := &font.Drawer{Dst: img, Src: image.NewUniform(c), Face: l.face}
	l.each(s, func(r rune, dx fixed.Int26_6) {
		d.Dot = fixed.Point26_6{X: fixed.I(x) + dx, Y: fixed.I(y)}
		d.DrawString(string(r))
	})
}

// has reports whether the font has every letter of s: a provider can write a
// title in any script.
func (l lettering) has(s string) bool {
	for _, r := range s {
		if i, err := l.font.GlyphIndex(nil, r); err != nil || i == 0 {
			return false
		}
	}

	return true
}

// wrap breaks s at its spaces into lines no wider than limit. What does not fit
// in most lines ends with "…".
func (l lettering) wrap(s string, limit, most int) []string {
	var lines []string

	line := ""

	for _, w := range strings.Fields(s) {
		next := strings.TrimSpace(line + " " + w)
		if line == "" || l.width(next) <= limit {
			line = next

			continue
		}

		lines = append(lines, line)
		line = w
	}

	lines = append(lines, line)

	if len(lines) > most {
		lines = lines[:most]
		lines[most-1] += "…"
	}

	for i, one := range lines {
		cut := []rune(strings.TrimSuffix(one, "…"))
		for l.width(one) > limit && len(cut) > 1 {
			cut = cut[:len(cut)-1]
			one = strings.TrimRight(string(cut), " ,.:;") + "…"
		}

		lines[i] = one
	}

	return lines
}

// balanced is wrap with lines of about the same length: no last line of one
// word.
func (l lettering) balanced(s string, limit, most int) []string {
	lines := l.wrap(s, limit, most)
	if len(lines) == 1 || strings.HasSuffix(lines[len(lines)-1], "…") {
		return lines
	}

	for narrow := limit; narrow > limit/2; narrow -= 12 {
		tight := l.wrap(s, narrow, most+1)
		if len(tight) != len(lines) {
			break
		}

		lines = tight
	}

	return lines
}

// --- shapes ------------------------------------------------------------------

// shape fills a path drawn in a box of w by h whose corner is at x, y.
func shape(img draw.Image, x, y, w, h int, c color.Color, path func(z *vector.Rasterizer)) {
	z := vector.NewRasterizer(w, h)
	path(z)
	z.Draw(img, image.Rect(x, y, x+w, y+h), image.NewUniform(c), image.Point{})
}

// rounded is a box with round corners; with r half of its height, a pill or a
// disc.
func rounded(x, y, w, h, r float32) func(*vector.Rasterizer) {
	const k = 0.5523

	return func(z *vector.Rasterizer) {
		q := r * (1 - k)

		z.MoveTo(x+r, y)
		z.LineTo(x+w-r, y)
		z.CubeTo(x+w-q, y, x+w, y+q, x+w, y+r)
		z.LineTo(x+w, y+h-r)
		z.CubeTo(x+w, y+h-q, x+w-q, y+h, x+w-r, y+h)
		z.LineTo(x+r, y+h)
		z.CubeTo(x+q, y+h, x, y+h-q, x, y+h-r)
		z.LineTo(x, y+r)
		z.CubeTo(x, y+q, x+q, y, x+r, y)
		z.ClosePath()
	}
}

func box(img draw.Image, x, y, w, h, r int, c color.Color) {
	shape(img, x, y, w, h, c, rounded(0, 0, float32(w), float32(h), float32(r)))
}

// shareGlyph is the shape of a status, as look.go draws it in a box of 20: a
// tick, a triangle, a half, a cross, a ring. The colour alone never says it.
func shareGlyph(img draw.Image, x, y, size int, st status.Status, ground color.Color) {
	c, u := hexColor(shareStatus[st].Shape), float32(size)/20
	fill := func(c color.Color, path func(*vector.Rasterizer)) { shape(img, x, y, size, size, c, path) }

	// line is a stroke with round ends.
	line := func(x1, y1, x2, y2 float32) {
		const r = .95

		dx, dy := x2-x1, y2-y1
		n := float32(1)

		if d := dx*dx + dy*dy; d > 0 {
			n = sqrt32(d)
		}

		px, py := -dy/n*r*u, dx/n*r*u

		fill(ground, func(z *vector.Rasterizer) {
			z.MoveTo(x1*u+px, y1*u+py)
			z.LineTo(x2*u+px, y2*u+py)
			z.LineTo(x2*u-px, y2*u-py)
			z.LineTo(x1*u-px, y1*u-py)
			z.ClosePath()
		})
		fill(ground, rounded((x1-r)*u, (y1-r)*u, 2*r*u, 2*r*u, r*u))
		fill(ground, rounded((x2-r)*u, (y2-r)*u, 2*r*u, 2*r*u, r*u))
	}

	disc := func(c color.Color, r float32) {
		fill(c, rounded((10-r)*u, (10-r)*u, 2*r*u, 2*r*u, r*u))
	}

	switch st {
	case status.Operational:
		disc(c, 8.5)
		line(6.3, 10.3, 8.8, 12.8)
		line(8.8, 12.8, 13.8, 7.5)
	case status.Degraded:
		fill(c, func(z *vector.Rasterizer) {
			z.MoveTo(10*u, 1.8*u)
			z.CubeTo(10.6*u, 1.8*u, 11.1*u, 2.1*u, 11.4*u, 2.6*u)
			z.LineTo(18.4*u, 15.2*u)
			z.CubeTo(19*u, 16.3*u, 18.2*u, 17.6*u, 17*u, 17.6*u)
			z.LineTo(3*u, 17.6*u)
			z.CubeTo(1.8*u, 17.6*u, 1*u, 16.3*u, 1.6*u, 15.2*u)
			z.LineTo(8.6*u, 2.6*u)
			z.CubeTo(8.9*u, 2.1*u, 9.4*u, 1.8*u, 10*u, 1.8*u)
			z.ClosePath()
		})
		line(10, 7, 10, 11.2)
		line(10, 14, 10, 14.01)
	case status.Partial:
		disc(c, 8.5)
		disc(ground, 6.5)
		fill(c, func(z *vector.Rasterizer) {
			const r, k = 7.5, 7.5 * .5523

			z.MoveTo(10*u, (10-r)*u)
			z.CubeTo((10+k)*u, (10-r)*u, (10+r)*u, (10-k)*u, (10+r)*u, 10*u)
			z.CubeTo((10+r)*u, (10+k)*u, (10+k)*u, (10+r)*u, 10*u, (10+r)*u)
			z.ClosePath()
		})
	case status.Major:
		fill(c, rounded(1.5*u, 1.5*u, 17*u, 17*u, 4.5*u))
		line(6.8, 6.8, 13.2, 13.2)
		line(13.2, 6.8, 6.8, 13.2)
	default:
		disc(c, 8.4)
		disc(ground, 6.6)
	}
}

// shareMark draws the logo's mark, 40x35 with its top left corner at x, y: four
// equal bars, the third one lower. One colour, never the colour of a status.
func shareMark(img draw.Image, x, y int, c color.RGBA) {
	for i, drop := range []int{0, 0, 11, 0} {
		box(img, x+11*i, y+drop, 8, 24, 1, c)
	}
}

// readLogo is a maker's logo as it is in web/static/logos, or nil where there
// is none to show.
func (w *Web) readLogo(name string) image.Image {
	name = logoName(name)
	if !w.logos[name] {
		return nil
	}

	b, err := fs.ReadFile(w.static, logoDir+name+logoExt)
	if err != nil {
		return nil
	}

	img, err := webp.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}

	return img
}

// putLogo draws a logo on a tile with round corners and the site's hairline.
func putLogo(img draw.Image, logo image.Image, x, y, size int) {
	r := size * 27 / 100
	box(img, x, y, size, size, r, hexColor(shareEdge))

	in := size - 4
	small := image.NewRGBA(image.Rect(0, 0, in, in))
	draw.Draw(small, small.Bounds(), image.White, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(small, small.Bounds(), logo, logo.Bounds(), xdraw.Over, nil)

	mask := image.NewAlpha(small.Bounds())
	box(mask, 0, 0, in, in, r-2, color.Alpha{A: 255})
	draw.DrawMask(img, image.Rect(x+2, y+2, x+2+in, y+2+in), small, image.Point{}, mask, image.Point{}, draw.Over)
}

// --- the image ---------------------------------------------------------------

// shareRow is how many logos the row under the site's own headline holds.
const shareRow = 9

// ShareImage draws what s says.
func (w *Web) ShareImage(s Share) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, w.drawShare(s)); err != nil {
		return nil, err
	}

	return bytes.Clone(buf.Bytes()), nil
}

func (w *Web) drawShare(s Share) *image.RGBA {
	heading, body := shareFonts()
	ink, sub := hexColor(shareInk), hexColor(shareSub)

	img := image.NewRGBA(image.Rect(0, 0, shareWidth, shareHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(hexColor(shareGround)), image.Point{}, draw.Src)

	// The top line: who says this, and when it was so.
	shareMark(img, shareLeft, 62, ink)
	lettersOf(heading, 40, -.01).draw(img, shareLeft+58, 91, ink, "OpenSI Health")

	small := lettersOf(body, 28, 0)
	if !s.At.IsZero() {
		at := "Independent status, " + s.At.UTC().Format("2 Jan, 15:04 UTC")
		small.draw(img, shareRight-small.width(at), 90, sub, at)
	}

	logo := w.readLogo(s.Logo)

	switch {
	case s.Name != "" && s.Title != "":
		w.shareIncident(img, s, logo)
	case s.Name != "":
		w.shareService(img, s, logo)
	default:
		w.shareSite(img, s)
	}

	return img
}

// sharePill draws a state in its colour and returns its width.
func sharePill(img draw.Image, x, y, size int, st status.Status, words string) int {
	_, body := shareFonts()
	c := shareStatus[st]
	h := size * 17 / 10

	l := lettersOf(body, float64(size), -.01)
	pad, glyph := size*6/10, size
	wide := pad + glyph + size*4/10 + l.width(words) + size*8/10

	box(img, x, y, wide, h, h/2, hexColor(c.Ground))
	shareGlyph(img, x+pad, y+(h-glyph)/2, glyph, st, hexColor(c.Ground))
	l.draw(img, x+pad+glyph+size*4/10, y+h/2+size*35/100, hexColor(c.Words), words)

	return wide
}

// shareSite is the site itself: what it is for, how it is now, and whose
// services it is about.
func (w *Web) shareSite(img draw.Image, s Share) {
	heading, _ := shareFonts()

	l := lettersOf(heading, 96, -.03)
	for i, line := range l.balanced(s.Title, shareTextMax, 2) {
		l.draw(img, shareLeft, 222+i*100, hexColor(shareInk), line)
	}

	sharePill(img, shareLeft, 364, 38, s.Status, s.State)

	const (
		top       = 474
		tile, gap = 84, 37
	)

	x := shareLeft

	for _, one := range s.Logos {
		logo := w.readLogo(one.Name)
		if logo == nil {
			continue
		}

		putLogo(img, logo, x, top, tile)

		if one.Status.Bad() {
			box(img, x+tile-26, top-16, 42, 42, 21, hexColor(shareGround))
			shareGlyph(img, x+tile-22, top-12, 34, one.Status, hexColor(shareGround))
		}

		x += tile + gap
	}
}

// shareService is one service: its logo, its name and how it is.
func (w *Web) shareService(img draw.Image, s Share, logo image.Image) {
	heading, body := shareFonts()
	x := shareLeft

	if logo != nil {
		putLogo(img, logo, x, 176, 128)
		x += 128 + 36
	}

	// A name is set as large as its length allows, on one line.
	size := 112.0
	for size > 52 && lettersOf(heading, size, -.03).width(s.Name) > shareRight-x {
		size -= 4
	}

	l := lettersOf(heading, size, -.03)
	l.draw(img, x, 240+int(size*.34), hexColor(shareInk), l.wrap(s.Name, shareRight-x, 1)[0])

	sharePill(img, shareLeft, 360, 60, s.Status, s.State)

	text := lettersOf(body, 36, 0)
	for i, line := range text.wrap(s.Line, shareTextMax, 2) {
		text.draw(img, shareLeft, 530+i*48, hexColor(shareSub), line)
	}
}

// shareIncident is one incident: whose, what the provider calls it, and whether
// it is over.
func (w *Web) shareIncident(img draw.Image, s Share, logo image.Image) {
	heading, body := shareFonts()
	x := shareLeft

	if logo != nil {
		putLogo(img, logo, x, 140, 72)
		x += 72 + 24
	}

	name := lettersOf(heading, 46, -.02)
	name.draw(img, x, 192, hexColor(shareInk), name.wrap(s.Name, shareRight-x, 1)[0])

	// Up to three lines, and smaller only when two larger ones don't hold it.
	l, step := lettersOf(heading, 84, -.03), 92
	lines := l.balanced(s.Title, shareTextMax, 9)

	if len(lines) > 2 {
		l, step = lettersOf(heading, 64, -.025), 74
		lines = l.balanced(s.Title, shareTextMax, 3)
	}

	// The title stands in the middle of the room it has.
	y := 372 - (len(lines)-1)*step/2 + step/4 - 6

	for i, line := range lines {
		l.draw(img, shareLeft, y+i*step, hexColor(shareInk), line)
	}

	wide := sharePill(img, shareLeft, 512, 40, s.Status, s.State)

	text := lettersOf(body, 34, 0)
	text.draw(img, shareLeft+wide+28, 512+34+13, hexColor(shareSub), text.wrap(s.Line, shareTextMax-wide-28, 1)[0])
}

func sqrt32(v float32) float32 {
	x := v
	for range 12 {
		x = (x + v/x) / 2
	}

	return x
}

// --- what it says ------------------------------------------------------------

// shareOfSite says how the services are, as the board counts them.
func (w *Web) shareOfSite(s *engine.Snapshot, now time.Time) Share {
	out := Share{Title: heroHeadline, At: now}

	h := w.hero(s, now)
	// The picture gives the hour it was so, and is kept: it says no "now".
	out.State, out.Status = strings.TrimSuffix(h.Title, " right now"), h.Status

	tiles := boardOf(s, now, nil)

	var bad []tile

	for _, t := range tiles {
		if t.Status.Bad() {
			bad = append(bad, t)
		}
	}

	if n := problems(tiles); n > 0 && !s.MonitoringDegraded {
		out.State = fmt.Sprintf("%d of %s %s a problem", n, Count(len(tiles), "service", "services"), plural(n, "has", "have"))
	}

	sort.SliceStable(bad, func(i, j int) bool { return bad[i].Status > bad[j].Status })

	if !s.MonitoringDegraded {
		for _, t := range bad[:min(len(bad), shareRow/3)] {
			if w.logos[logoName(t.V.Def.Slug)] {
				out.Logos = append(out.Logos, ShareLogo{t.V.Def.Slug, t.Status})
			}
		}
	}

	for _, slug := range signs {
		if len(out.Logos) == shareRow {
			break
		}

		if w.logos[slug] && !slices.ContainsFunc(bad, func(t tile) bool { return t.V.Def.Slug == slug }) {
			out.Logos = append(out.Logos, ShareLogo{Name: slug})
		}
	}

	return out
}

// shareOfService says how one service is, and what says so.
func (w *Web) shareOfService(s *engine.Snapshot, v *engine.Service, now time.Time) Share {
	out := Share{Name: v.Def.Name, Logo: v.Def.Slug, State: v.Status.Label(), Status: v.Status, Line: shareLine(v), At: now}

	switch {
	case noSource(v):
		out.State, out.At = "Coming soon", time.Time{}
	case s.MonitoringDegraded:
		out.State, out.Status, out.Line = "No fresh reading", status.NoData, checksLate
	case v.Status.Bad() && v.Official >= v.Status && v.Open != nil && v.Open.Detail.OfficialTitle != "":
		// What is wrong, in the provider's words, is more than who says so.
		if _, body := shareFonts(); lettersOf(body, 36, 0).has(v.Open.Detail.OfficialTitle) {
			out.Line = v.Open.Detail.OfficialTitle
		}
	}

	return out
}

// checksLate is said in place of how something is while our own checks are late.
const checksLate = "Our own checks are running late. This is our problem, not theirs."

// shareAlt is a service's share image in words.
func shareAlt(v *engine.Service) string {
	return "The status of " + theName(v.Def.Name) + ", on OpenSI Health."
}

// shareLine is the one line of figures on a service's share image.
func shareLine(v *engine.Service) string {
	line := "No fresh reading"

	switch {
	case noSource(v):
		line = "No status source yet"
	case Blind(v):
		line = "Its status page doesn’t monitor the parts it lists"
	}

	// A status with no figure of ours still has a source: the image names
	// it, as the cards do.
	if note := SourceNote(v); note != "" && v.Status != status.NoData {
		line = note
	}

	// A figure of checks that the API server answers is not uptime.
	if v.HasUptime && reachOnly(v) {
		line = reachTitle + " " + engine.Pct(v.Uptime24h) + " of checks over 24 hours"
	}

	if v.HasUptime && !reachOnly(v) {
		line = "Uptime " + engine.Pct(v.Uptime24h) + " over 24 hours"

		if v.P95Hour > 0 {
			line += " · p95 first token " + MS(v.P95Hour)
		}
	}

	return line
}

// shareOfIncident says what an incident is, and whether it is over.
func (w *Web) shareOfIncident(s *engine.Snapshot, inc *incident.Incident, now time.Time) Share {
	name, title := shownIncident(s, inc)
	if inc.FromOfficial() && inc.Detail.OfficialTitle != "" {
		// In a script our font does not have, our own words.
		if heading, _ := shareFonts(); lettersOf(heading, 66, 0).has(inc.Detail.OfficialTitle) {
			title = inc.Detail.OfficialTitle
		}
	}

	out := Share{Name: name, Logo: inc.Service, Title: title, At: now}

	switch {
	case !inc.Open():
		out.State, out.Status = "Resolved", status.Operational
	case s.MonitoringDegraded:
		out.State, out.Status = "No fresh reading", status.NoData
	case inc.Detail.LongRunning:
		out.State, out.Status = "Long-running", status.NoData
	case inc.Recovering():
		out.State, out.Status = "Recovering", status.Operational
	default:
		// The picture gives the hour it was so, and is kept: it says no "now".
		out.State, out.Status = strings.TrimSuffix(inc.LevelWord(), " now"), inc.Level()
	}

	at, known := inc.Began()
	if !known {
		return out
	}

	out.Line = "Since " + at.UTC().Format("2 Jan, 15:04 UTC")
	if at.UTC().Year() != now.Year() {
		out.Line = "Since " + at.UTC().Format("2 Jan 2006")
	}

	if inc.Detail.LongRunning {
		out.Line += " · not counted as down"
	}

	if !inc.Open() {
		out.Line = at.UTC().Format("2 Jan 2006")
		if d := shownDuration(inc, now); d != "" {
			out.Line += " · lasted " + d
		}
	}

	return out
}

// shareOf is what the share image of a service, an incident ("incident-" and
// its number) or the site says.
func (w *Web) shareOf(s *engine.Snapshot, name string, now time.Time) (Share, error) {
	if name == "site" {
		return w.shareOfSite(s, now), nil
	}

	if raw, ok := strings.CutPrefix(name, "incident-"); ok {
		if id, ok := incidentID(raw); ok {
			if inc := s.Incident(id); inc != nil {
				return w.shareOfIncident(s, inc, now), nil
			}
		}
	}

	// A product people ask about by its own name (ChatGPT) shows its maker's
	// status under that name, as its page does.
	if n := s.Catalog().Named(name); n != nil {
		if v := s.Service(n.Of.Slug); v != nil {
			out := w.shareOfService(s, v, now)
			out.Name = n.Name

			return out, nil
		}
	}

	if v := s.Service(name); v != nil {
		return w.shareOfService(s, v, now), nil
	}

	return Share{}, httpx.NotFound("unknown service")
}

// incidentID reads an incident's number as our links write it.
func incidentID(raw string) (uint64, bool) {
	id, err := strconv.ParseUint(raw, 10, 64)

	return id, err == nil && strconv.FormatUint(id, 10) == raw
}

const (
	// picturesKept is how many share images are held at once, and
	// incidentPictures how many of incidents are drawn in one minute. After
	// those, a link to an incident shows the picture of its service.
	picturesKept     = 1000
	incidentPictures = 30
)

// pictures are the share images drawn in the last minute.
type pictures struct {
	mu        sync.Mutex // one is drawn at a time
	of        map[string]cached
	minute    time.Time
	incidents int
}

// og is GET /og/{slug}.png.
func (w *Web) og(ctx *gofr.Context) (any, error) {
	b, err := w.picture(ctx.PathParam("slug"))
	if err != nil {
		return nil, err
	}

	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=60")

	return httpx.Bytes("image/png", b), nil
}

// picture is the share image of a name, at most a minute old. Drawing one is
// the most expensive thing a page does.
func (w *Web) picture(name string) ([]byte, error) {
	s, now := w.Engine.Snapshot().Public(), w.Now().UTC()

	share, err := w.shareOf(s, name, now)
	if err != nil {
		return nil, err
	}

	// A service's other names share its one picture.
	if v := s.Service(name); v != nil && s.Catalog().Named(name) == nil {
		name = v.Def.Slug
	}

	p := &w.pictures

	p.mu.Lock()
	defer p.mu.Unlock()

	fresh := func(name string) ([]byte, bool) {
		c, ok := p.of[name]

		return c.body, ok && now.Sub(c.at) < time.Minute
	}

	if b, ok := fresh(name); ok {
		return b, nil
	}

	if raw, ok := strings.CutPrefix(name, "incident-"); ok {
		if now.Sub(p.minute) >= time.Minute {
			p.minute, p.incidents = now, 0
		}

		if p.incidents++; p.incidents > incidentPictures {
			id, _ := incidentID(raw)
			name = s.Incident(id).Service

			if share, err = w.shareOf(s, name, now); err != nil {
				name = "site"
				share = w.shareOfSite(s, now)
			}

			if b, ok := fresh(name); ok {
				return b, nil
			}
		}
	}

	b, err := w.ShareImage(share)
	if err != nil {
		return nil, err
	}

	if len(p.of) >= picturesKept {
		maps.DeleteFunc(p.of, func(_ string, c cached) bool { return now.Sub(c.at) >= time.Minute })
	}

	if p.of == nil || len(p.of) >= picturesKept {
		p.of = map[string]cached{}
	}

	p.of[name] = cached{body: b, at: now}

	return b, nil
}
