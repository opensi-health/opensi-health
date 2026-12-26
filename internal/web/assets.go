package web

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Colours of each status, shared by the badge and the share image.
var statusHex = map[status.Status]string{
	status.Operational: "#2E7D5B", status.Degraded: "#B7791F", status.Partial: "#C9743F",
	status.Major: "#B33A3A", status.NoData: "#7C8A87",
}

// --- badge -------------------------------------------------------------------

// Badge renders the two-part SVG badge. Widths are estimated from character
// counts, which is what every badge service does: the font is not ours to
// measure in the reader's README.
func Badge(label, value, colour string) []byte {
	return NamedBadge(label, value, colour, label+": "+value)
}

// BadgeName is the accessible name and hover title of a service's badge. The
// two visible words are the slug and the status; the name says the rest: it
// is a Super Intelligence status, and it is OpenSI Health's, not the provider's own.
func BadgeName(slug, value string) string {
	return slug + " Super Intelligence status: " + value + " · OpenSI Health"
}

// NamedBadge is Badge with a name other than its two visible words.
func NamedBadge(label, value, colour, name string) []byte {
	lw := 12 + 7*len(label)
	vw := 12 + 7*len(value)
	total := lw + vw
	label, value, name = html.EscapeString(label), html.EscapeString(value), html.EscapeString(name)

	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="22" role="img" aria-label="%s">`+
		`<title>%s</title><clipPath id="r"><rect width="%d" height="22" rx="5" fill="#fff"/></clipPath>`+
		`<g clip-path="url(#r)"><rect width="%d" height="22" fill="#2C3D3A"/><rect x="%d" width="%d" height="22" fill="%s"/></g>`+
		`<g fill="#fff" font-family="ui-monospace,SFMono-Regular,Menlo,Consolas,monospace" font-size="12" text-anchor="middle">`+
		`<text x="%.1f" y="15">%s</text><text x="%.1f" y="15">%s</text></g></svg>`,
		total, name, name, total, lw, lw, vw, colour,
		float64(lw)/2, label, float64(lw)+float64(vw)/2, value))
}

func (w *Web) badge(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	v := w.Engine.Snapshot().Public().Service(slug)
	if v == nil {
		return nil, httpx.NotFound("unknown service")
	}

	// A slug that names a product the official page leaves out is not the
	// badge's label.
	label := v.Def.Slug
	if v.Def.Unseen(label) != nil {
		label = strings.ToLower(v.Def.Name)
	}

	// No source is not a status: the badge says so, in the neutral colour.
	if noSource(v) {
		httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=60")

		return httpx.Bytes("image/svg+xml; charset=utf-8", NamedBadge(label, "coming soon", statusHex[status.NoData], BadgeName(label, "coming soon"))), nil
	}

	st := v.Status
	if w.Engine.Snapshot().Public().MonitoringDegraded {
		st = status.NoData
	}

	ex := httpx.From(ctx)
	ex.SetHeader("Cache-Control", "public, max-age=60")

	value := strings.ToLower(st.Label())

	return httpx.Bytes("image/svg+xml; charset=utf-8", NamedBadge(label, value, statusHex[st], BadgeName(label, value))), nil
}

func (w *Web) embed(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	return w.public(ctx, "embed|"+slug, func() (string, *Page, error) {
		p := w.page("", "", "/embed/"+slug)

		v := p.S.Service(slug)
		if v == nil {
			return "", nil, httpx.NotFound("We don’t track a service called “" + slug + "”.")
		}

		// It waits for its first reading: what other sites embed is not there.
		if !present(v) {
			return "", nil, httpx.NotFound("We have no reading of " + theName(v.Def.Name) + " yet.")
		}

		p.Title = v.Def.Name + " status"
		p.NoIndex = true
		p.D = map[string]any{"V": v, "Soon": noSource(v)}

		// The widget is meant to be framed by other sites.
		httpx.From(ctx).SetHeader("Content-Security-Policy", w.CSP(true))

		return "embed", p, nil
	})
}

// --- share image -------------------------------------------------------------

var (
	fontOnce              sync.Once
	fontBold, fontRegular *opentype.Font
)

func face(f *opentype.Font, size float64) font.Face {
	fc, _ := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})

	return fc
}

func hexColor(s string) color.RGBA {
	var r, g, b uint8

	fmt.Sscanf(s, "#%02x%02x%02x", &r, &g, &b)

	return color.RGBA{r, g, b, 255}
}

func text(img draw.Image, f font.Face, x, y int, c color.Color, s string) {
	d := &font.Drawer{Dst: img, Src: image.NewUniform(c), Face: f, Dot: fixed.P(x, y)}
	d.DrawString(s)
}

func disc(img draw.Image, cx, cy, r int, c color.RGBA) {
	for y := -r; y <= r; y++ {
		for x := -r; x <= r; x++ {
			if x*x+y*y <= r*r {
				img.Set(cx+x, cy+y, c)
			}
		}
	}
}

// shareMark draws the logo's mark, 30x26 with its top left corner at x, y: four
// equal bars, the third one lower. One colour, never the colour of a status.
func shareMark(img draw.Image, x, y int, c color.RGBA) {
	for i, drop := range []int{0, 0, 8, 0} {
		bar := image.Rect(0, 0, 6, 18).Add(image.Pt(x+8*i, y+drop))
		draw.Draw(img, bar, image.NewUniform(c), image.Point{}, draw.Src)
	}
}

// The share image is 1200x630 with a card inset by 60px; text starts 110px
// from the left and must end before the card does.
const (
	shareLeft  = 110
	shareRight = 1140 - 50
)

// drawn is one string of the share image: where it goes and how it looks.
type drawn struct {
	Font   *opentype.Font
	Size   float64
	X, Y   int
	Colour color.RGBA
	Text   string
}

func (d drawn) width() int {
	return font.MeasureString(face(d.Font, d.Size), d.Text).Ceil()
}

// shareStrings is every string the share image draws, in order. The title is
// set as large as its length allows.
func shareStrings(title, line, label string, st status.Status) []drawn {
	fontOnce.Do(func() {
		fontBold, _ = opentype.Parse(gobold.TTF)
		fontRegular, _ = opentype.Parse(goregular.TTF)
	})

	ink, sub := hexColor("#17262A"), hexColor("#4D5F5C")

	size := 84.0
	if len(title) > 18 {
		size = 64
	}

	if len(title) > 28 {
		size = 48
	}

	// A count of letters is a guess at a width; a title that still runs past
	// the card is set smaller until it fits.
	for size > 28 && (drawn{Font: fontBold, Size: size, X: shareLeft, Text: title}).width() > shareRight-shareLeft {
		size -= 4
	}

	return []drawn{
		{fontBold, 34, 154, 144, ink, "OpenSI Health"},
		{fontBold, size, shareLeft, 300, ink, title},
		{fontBold, 46, 168, 404, hexColor(statusHex[st]), label},
		{fontRegular, 30, shareLeft, 474, sub, line},
		{fontRegular, 24, shareLeft, 530, sub, "Independent Super Intelligence status. Not affiliated with any provider."},
	}
}

// ShareImage draws the 1200x630 image used when a page is shared. It uses
// the Go fonts, which ship inside the Go module and need no download.
func ShareImage(title, line, label string, st status.Status) ([]byte, error) {
	strs := shareStrings(title, line, label, st)

	img := image.NewRGBA(image.Rect(0, 0, 1200, 630))
	draw.Draw(img, img.Bounds(), image.NewUniform(hexColor("#EEF3F1")), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(60, 60, 1140, 570), image.NewUniform(hexColor("#FAFCFB")), image.Point{}, draw.Src)

	shareMark(img, shareLeft, 119, hexColor("#17262A"))
	disc(img, 130, 388, 18, hexColor(statusHex[st]))

	for _, d := range strs {
		text(img, face(d.Font, d.Size), d.X, d.Y, d.Colour, d.Text)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// shareLine is the one line of figures on a service's share image.
func shareLine(v *engine.Service) string {
	line := "No fresh signal"
	if noSource(v) {
		line = "No status source yet"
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

// shareText is what the share image of a service, or of the site, says.
func (w *Web) shareText(s *engine.Snapshot, slug string) (title, line, label string, st status.Status, err error) {
	title, line, label, st = heroHeadline, shareClaim, "Live Super Intelligence status", status.Operational

	if slug != "site" {
		v := s.Service(slug)
		if v == nil {
			return "", "", "", st, httpx.NotFound("unknown service")
		}

		title, label, st = v.Def.Name, v.Status.Label(), v.Status
		line = shareLine(v)

		if noSource(v) {
			label = "Coming soon"
		}
	} else if t := s.Totals; t.Monitored > 0 {
		tiles := boardOf(s, w.Now(), nil)
		wide := ""
		if len(longEvents(s)) > 0 {
			wide = "wide "
		}

		line = fmt.Sprintf("%d of %d Super Intelligence services with no %sproblem right now", len(tiles)-problems(tiles), len(tiles), wide)
		if t.Worst != nil {
			st = t.Worst.Status
		}

		label = w.hero(s, w.Now()).Title
	}

	return title, line, label, st, nil
}

func (w *Web) og(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")
	ex := httpx.From(ctx)

	title, line, label, st, err := w.shareText(w.Engine.Snapshot().Public(), slug)
	if err != nil {
		return nil, err
	}

	// PNG encoding is the most expensive thing a page does, so it is cached
	// like a page.
	key := "og|" + slug

	w.mu.Lock()
	c, ok := w.cache[key]
	w.mu.Unlock()

	if !ok || w.Now().Sub(c.at) >= time.Minute {
		b, err := ShareImage(title, line, label, st)
		if err != nil {
			return nil, err
		}

		c = cached{body: b, at: w.Now()}

		w.mu.Lock()
		w.cache[key] = c
		w.mu.Unlock()
	}

	ex.SetHeader("Cache-Control", "public, max-age=60")

	return httpx.Bytes("image/png", c.body), nil
}

// --- discovery ---------------------------------------------------------------

type urlset struct {
	XMLName xml.Name `xml:"urlset"`
	NS      string   `xml:"xmlns,attr"`
	URLs    []sitemapURL
}

type sitemapURL struct {
	XMLName xml.Name `xml:"url"`
	Loc     string   `xml:"loc"`
	LastMod string   `xml:"lastmod,omitempty"`
	Freq    string   `xml:"changefreq,omitempty"`
}

// pagePaths lists every public page that answers under its own address. A page
// is only listed when real data or a real official signal exists for it. The
// sitemap has those of them that a search engine is offered (SitemapPaths).
func (w *Web) pagePaths(s *engine.Snapshot) []string {
	out := []string{"/", "/tools", "/incidents", problemDaysPath, downOrMePath, "/map", "/methodology", "/" + uptimeCounted, "/docs/api", "/about", "/contribute", "/privacy", "/terms"}

	out = append(out, w.howtoPaths()...)
	out = append(out, w.aiPaths()...)

	if w.PrivateChecks != nil {
		out = append(out, "/watch")
	}

	if w.Sponsors != nil && w.Sponsors(false).Open {
		out = append(out, "/sponsor")
	}

	// The refund policy is a page only where something is sold.
	if w.Selling() {
		out = append(out, "/refund")
	}

	if FastestReady(s) {
		out = append(out, "/fastest-llm-api")
	}

	if len(w.comparable(s)) >= 2 {
		out = append(out, "/compare")
	}

	if driftReady(s) {
		out = append(out, "/drift")
	}

	// The pricing page is there whatever is connected: a plan that cannot be
	// bought yet is shown as "coming soon".
	out = append(out, "/pricing")

	// A category and each page of it after the first: each is a page of
	// its own address.
	inCat := map[catalog.Category]int{}
	for _, v := range listed(s) {
		inCat[v.Def.Category]++
	}

	for _, c := range catalog.Categories {
		out = append(out, "/tools/"+string(c))

		for page := 2; (page-1)*perPage < inCat[c]; page++ {
			out = append(out, pageURL("/tools/"+string(c), page))
		}
	}

	var comparable []*engine.Service

	for _, v := range s.Services {
		// A service that is coming soon has no status to answer with: its pages
		// answer a visitor and are not offered to a search engine (see soon).
		if !present(v) || noSource(v) {
			continue
		}

		out = append(out, "/status/"+v.Def.Slug, "/is-"+v.Def.Slug+"-down")

		for _, m := range v.Models {
			if m.Status != status.NoData || m.Called24h() {
				out = append(out, "/status/"+v.Def.Slug+"/"+m.Slug)
			}
		}

		if w.ranked(v) {
			comparable = append(comparable, v)
		}
	}

	// Alias pages ("is chat gpt down") answer, and carry a canonical link to
	// the main page. A sitemap lists canonical pages only, so they are not
	// here: a search engine reads a listed page that points elsewhere as a
	// contradiction.

	// A named alias is a search of its own ("is chatgpt down") and its page
	// is its own canonical. /status/<named alias> is the provider's page.
	for _, v := range s.Services {
		if !present(v) || noSource(v) {
			continue
		}

		for _, n := range v.Def.Also {
			out = append(out, "/is-"+n.Slug+"-down")
		}
	}

	// A comparison is listed when a status page links to it: a pair of
	// related services that both have figures of ours (see status). Any
	// other pair still answers, and no page leads to it, so it is not here.
	pairs := map[string]bool{}

	for _, a := range comparable {
		for _, r := range a.Related {
			if b := s.Service(r.Slug); b != nil && w.ranked(b) {
				if u := compareURL(s, a, b); !pairs[u] {
					pairs[u] = true

					out = append(out, u)
				}
			}
		}
	}

	for _, list := range [][]*incident.Incident{s.Incidents, s.LongRunning} {
		for _, inc := range list {
			out = append(out, incidentPath(inc))
		}
	}

	// The incident list shows the past incidents a page at a time.
	past := 0

	for _, row := range w.listRows(s, listFilter{}, w.Now()) {
		if !row.I.Open() {
			past++
		}
	}

	out = append(out, laterPages("/incidents", past)...)

	// /reports is not here: it redirects to the newest month.
	if w.Reports != nil {
		for _, m := range w.Reports.Months(s, w.Now()) {
			out = append(out, "/reports/"+m)
		}
	}

	return append(out, w.familyPaths(s)...)
}

func incidentPath(inc *incident.Incident) string { return fmt.Sprintf("/incidents/%d", inc.ID) }

// started is when this process started.
var started = time.Now().UTC()

var (
	builtOnce sync.Once
	built     time.Time
)

// builtAt is when the code that serves the pages was made: the commit time
// that the Go toolchain stamps into a binary built from a repository
// (vcs.time), else the time this process started. A page made only of the
// code and the catalog changes when they do.
func builtAt() time.Time {
	builtOnce.Do(func() {
		info, ok := debug.ReadBuildInfo()
		built = buildTime(info, ok, started)
	})

	return built
}

// buildTime reads vcs.time from the build information, else gives start.
func buildTime(info *debug.BuildInfo, ok bool, start time.Time) time.Time {
	if ok && info != nil {
		for _, st := range info.Settings {
			if st.Key != "vcs.time" {
				continue
			}

			if at, err := time.Parse(time.RFC3339, st.Value); err == nil {
				return at.UTC()
			}
		}
	}

	return start.UTC()
}

// incidentUpdated is the last thing that happened to an incident: its start,
// its end, or the newest line of its timeline, whichever is latest. An open
// incident is dated by its newest line.
func incidentUpdated(inc *incident.Incident) time.Time {
	at := inc.StartedAt
	if inc.ResolvedAt.After(at) {
		at = inc.ResolvedAt
	}

	for _, e := range inc.Detail.Timeline {
		if e.At.After(at) {
			at = e.At
		}
	}

	return at
}

// lastChanges dates every page of the sitemap with the last time something of
// its own changed, as far as the snapshot knows it. A search engine stops
// trusting the dates of a site whose dates move without the page moving, so
// each date comes from what the page shows:
//
//   - an incident's page: the last thing that happened to it
//     (incidentUpdated);
//   - a service's pages (/status/<slug>, its models' pages and every
//     /is-<name>-down that answers for it): the newest update of its
//     incidents, those of its provider's other products included, since the
//     page lists them. The snapshot keeps no time of a status change of its
//     own; a status that turns bad opens an incident;
//   - the home page, /tools and its categories, and the incident list and
//     its later pages: the newest incident update of any service;
//   - a month's report and a service's month: when the report was made;
//   - everything else, and any of the above with nothing to go on: when the
//     code was made (builtAt).
func (w *Web) lastChanges(s *engine.Snapshot, paths []string) map[string]string {
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	build := stamp(builtAt())

	var newest time.Time

	byService := map[uint32]time.Time{}
	byPath := map[string]time.Time{}

	for _, list := range [][]*incident.Incident{s.Incidents, s.Others, s.LongRunning} {
		for _, inc := range list {
			at := incidentUpdated(inc)

			if at.After(byService[inc.ServiceID]) {
				byService[inc.ServiceID] = at
			}

			if at.After(newest) {
				newest = at
			}

			byPath[incidentPath(inc)] = at
		}
	}

	// The names a service answers to: its slug and its named aliases.
	names := map[string]*engine.Service{}

	for _, v := range s.Services {
		names[v.Def.Slug] = v

		for _, n := range v.Def.Also {
			names[n.Slug] = v
		}
	}

	ofService := func(name string) string {
		v := names[name]
		if v == nil {
			v = s.Service(name)
		}

		if v == nil {
			return build
		}

		if at, ok := byService[v.Def.ID]; ok {
			return stamp(at)
		}

		return build
	}

	reports := map[string]string{}

	ofMonth := func(month string) string {
		if mod, ok := reports[month]; ok {
			return mod
		}

		mod := build

		if w.Reports != nil {
			if rep := w.Reports.Get(s, month, w.Now()); rep != nil && !rep.Generated.IsZero() {
				mod = stamp(rep.Generated)
			}
		}

		reports[month] = mod

		return mod
	}

	out := make(map[string]string, len(paths))

	for _, p := range paths {
		seg := strings.Split(strings.Trim(p, "/"), "/")

		switch {
		case p == "/" || p == "/map" || p == "/tools" || strings.HasPrefix(p, "/tools/") || p == "/incidents" || strings.HasPrefix(p, "/incidents?"):
			out[p] = build
			if !newest.IsZero() {
				out[p] = stamp(newest)
			}
		case strings.HasPrefix(p, "/incidents/"):
			out[p] = build
			if at, ok := byPath[p]; ok {
				out[p] = stamp(at)
			}
		case seg[0] == "affected-by" && len(seg) == 2:
			out[p] = build
			at := impactUpdated(s, seg[1], byService)
			// What a past notice adds to the page changed last when its words
			// were checked: a build or a restart changes none of it.
			if u, ok := s.ImpactOf(seg[1]); ok {
				if checked := noticesChecked(s, u.Slug, w.Now()); checked.After(at) {
					at = checked
				}
			}

			if !at.IsZero() {
				out[p] = stamp(at)
			}
		case seg[0] == "status" && len(seg) >= 2:
			out[p] = ofService(seg[1])
		case len(seg) == 1 && strings.HasPrefix(seg[0], "is-") && strings.HasSuffix(seg[0], "-down"):
			out[p] = ofService(strings.TrimSuffix(strings.TrimPrefix(seg[0], "is-"), "-down"))
		case seg[0] == "reports" && len(seg) == 2:
			out[p] = ofMonth(seg[1])
		case seg[0] == "uptime" && len(seg) == 3:
			out[p] = ofMonth(seg[2])
		default:
			out[p] = build
		}
	}

	return out
}

func (w *Web) sitemap(ctx *gofr.Context) (any, error) {
	s := w.Engine.Snapshot().Public()
	set := urlset{NS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	paths := w.SitemapPaths(s)
	changed := w.lastChanges(s, paths)

	for _, p := range paths {
		freq := "hourly"
		if strings.HasPrefix(p, "/incidents/") || strings.HasPrefix(p, "/reports/") || strings.HasPrefix(p, "/uptime/") {
			freq = "weekly"
		}

		set.URLs = append(set.URLs, sitemapURL{Loc: w.BaseURL + p, LastMod: changed[p], Freq: freq})
	}

	b, err := xml.Marshal(set)
	if err != nil {
		return nil, err
	}

	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=600")

	return httpx.Bytes("application/xml; charset=utf-8", append([]byte(xml.Header), b...)), nil
}

// answerCrawlers are the user agents of the crawlers that feed answer engines,
// each as its owner documents it (read on 2026-10-08): OpenAI
// (platform.openai.com/docs/bots), Anthropic (support.claude.com, article
// 8896518), Perplexity (docs.perplexity.ai/guides/bots) and Google
// (Google-Extended, in its list of common crawlers).
var answerCrawlers = []string{
	"GPTBot", "OAI-SearchBot", "ChatGPT-User",
	"ClaudeBot", "Claude-SearchBot", "Claude-User",
	"PerplexityBot", "Perplexity-User",
	"Google-Extended",
}

func (w *Web) robots(ctx *gofr.Context) (any, error) {
	// The two public, read-only endpoints and the description of the API are
	// open: /use-cases/agents and /docs/api send an agent to them. The rest of
	// /api/ is not for a crawler.
	const rules = "Allow: /\nAllow: /api/v1/status\nAllow: /api/v1/impact\nAllow: /api/v1/openapi.json\nDisallow: /app\nDisallow: /admin\nDisallow: /api/\nDisallow: /internal/\nDisallow: /pulse/\nDisallow: /embed/\n"

	// The crawlers of answer engines are welcome, and are told so by name: a
	// crawler that finds its own group reads that group and not the general
	// one, so each group repeats every rule. Each bot has a group of its own,
	// so no checker reads a User-agent line as having no rule under it.
	// /llms.txt is the page written for them.
	var named strings.Builder
	for _, bot := range answerCrawlers {
		named.WriteString("User-agent: " + bot + "\n" + rules + "\n")
	}

	body := "User-agent: *\n" + rules + "\n" + named.String() + "Sitemap: " + w.BaseURL + "/sitemap.xml\n"

	return httpx.Bytes("text/plain; charset=utf-8", []byte(body)), nil
}

type rssFeed struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Atom    string   `xml:"xmlns:atom,attr"`
	Channel struct {
		Self        atomLink  `xml:"atom:link"`
		Title       string    `xml:"title"`
		Link        string    `xml:"link"`
		Description string    `xml:"description"`
		BuildDate   string    `xml:"lastBuildDate"`
		Items       []rssItem `xml:"item"`
	} `xml:"channel"`
}

// atomLink is the feed's own address, which a feed reader and the W3C
// validator ask of an RSS 2.0 feed. It comes before <link>: a reader that
// matches elements by their local name alone then still ends on the
// channel's own link.
type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	GUID        string `xml:"guid"`
	PubDate     string `xml:"pubDate"`
	Description string `xml:"description"`
}

func (w *Web) rss(ctx *gofr.Context) (any, error) {
	return w.feed(ctx, "/rss/incidents.xml", "OpenSI Health: Super Intelligence incidents", w.BaseURL+"/incidents",
		"Outages and slowdowns of Super Intelligence services, from official status pages and our own checks.", nil)
}

// rssService is one provider's incident feed: what /rss/incidents.xml lists,
// kept to that provider, so a team that depends on one API can follow it in a
// feed reader or a chat app's RSS integration with no account.
func (w *Web) rssService(ctx *gofr.Context) (any, error) {
	v := w.Engine.Snapshot().Public().Service(ctx.PathParam("slug"))
	if v == nil {
		return nil, httpx.NotFound("unknown service")
	}

	name := v.Def.FullName()

	return w.feed(ctx, "/rss/"+v.Def.Slug+".xml", "OpenSI Health: "+name+" incidents", w.BaseURL+"/status/"+v.Def.Slug,
		feedAbout(v), &v.Def.ID)
}

// feedAbout is the description of one service's feed: it names the sources the
// service has, and says of one with none that nothing can come yet.
func feedAbout(v *engine.Service) string {
	about := "Outages and slowdowns of " + v.Def.FullName()
	if noSource(v) {
		return about + ". " + noSourceWhy(v)
	}

	return about + ", from " + checkedBy(v) + "."
}

// feed writes the incident feed at path, of one service when only is set.
func (w *Web) feed(ctx *gofr.Context, path, title, link, desc string, only *uint32) (any, error) {
	s := w.Engine.Snapshot().Public()
	now := w.Now()

	var f rssFeed

	f.Version = "2.0"
	f.Atom = "http://www.w3.org/2005/Atom"
	f.Channel.Self = atomLink{Href: w.BaseURL + path, Rel: "self", Type: "application/rss+xml"}
	f.Channel.Title = title
	f.Channel.Link = link
	f.Channel.Description = desc

	// An item is dated by our first reading of it, so that a reader's list
	// shows it as new when it appears here; its text keeps the provider's start.
	rows := slices.Clone(incidentRows(s))
	slices.SortStableFunc(rows, func(a, b incidentRow) int { return b.I.StartedAt.Compare(a.I.StartedAt) })

	// An item is named as /incidents names it.
	for _, row := range rows {
		if len(f.Channel.Items) == 50 {
			break
		}

		// Another product's incident and a long-running regional event are
		// listed on the pages, and are not sent to those who follow this
		// service's incidents.
		inc := row.I
		if (only != nil && inc.ServiceID != *only) || inc.Detail.Other != "" || inc.Detail.LongRunning {
			continue
		}

		link := fmt.Sprintf("%s/incidents/%d", w.BaseURL, inc.ID)
		state := "resolved"

		switch {
		case inc.Recovering():
			state = "recovering"
		case inc.Open():
			state = "ongoing"
		}

		// The provider's own title tells two incidents of one service apart.
		title := row.Name + strings.TrimPrefix(incident.Title(inc), inc.ServiceName)
		if inc.FromOfficial() && inc.Detail.OfficialTitle != "" {
			title += ": " + cut(inc.Detail.OfficialTitle, rowTitleMax)
		}

		text := Summary(inc, now)

		f.Channel.Items = append(f.Channel.Items, rssItem{
			Title: title + " (" + state + ")", Link: link, GUID: link,
			PubDate: inc.StartedAt.UTC().Format(time.RFC1123Z), Description: text,
		})
	}

	// The feed was last built with its newest item, or, for an empty feed,
	// now.
	built := now
	if len(f.Channel.Items) > 0 {
		built = time.Time{}

		for _, it := range f.Channel.Items {
			if at, err := time.Parse(time.RFC1123Z, it.PubDate); err == nil && at.After(built) {
				built = at
			}
		}
	}

	f.Channel.BuildDate = built.UTC().Format(time.RFC1123Z)

	b, err := xml.Marshal(f)
	if err != nil {
		return nil, err
	}

	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=60")

	return httpx.Bytes("application/rss+xml; charset=utf-8", append([]byte(xml.Header), b...)), nil
}

// --- forms -------------------------------------------------------------------

// Report counts one "I'm having a problem" click. It is shared by the page
// form and the public API.
func (w *Web) Report(ctx *gofr.Context, slug string) (*engine.Service, error) {
	ex := httpx.From(ctx)

	if !w.Config.Get().Cost.Flags.Crowd {
		return nil, httpx.NotFound("Problem reports are switched off on this site.")
	}

	v := w.Engine.Snapshot().Public().Service(slug)
	if v == nil {
		return nil, httpx.NotFound("unknown service")
	}

	if !ex.SameOrigin(w.BaseURL) {
		return nil, httpx.Forbidden("cross-site request refused")
	}

	// The limit is per visitor and per service, held in memory. The IP is
	// used as a counter key for ten minutes and is never written anywhere.
	key, now := ex.IP+"|"+v.Def.Slug, w.Now()
	if !w.reportLimit.Allow(key) {
		if w.sent.wasTaken(key) {
			return nil, httpx.TooMany("You took your report back. You can report this again in a few minutes.")
		}

		return nil, httpx.TooMany("You have already reported this. Thanks, it is counted.")
	}

	w.Engine.Report(v.Def.ID, now.UTC())
	w.sent.add(key, ex.Header.Get("User-Agent"), now)

	// Anonymous on purpose: which service, never who.
	w.track(ex, "", "problem_reported", map[string]any{"service": v.Def.Slug, "category": string(v.Def.Category), "status": v.Status.Slug()})

	return v, nil
}

// serviceSlug is the slug of the service an address names, or "".
func (w *Web) serviceSlug(slug string) string {
	if v := w.Engine.Snapshot().Public().Service(slug); v != nil {
		return v.Def.Slug
	}

	return ""
}

func (w *Web) reportProblem(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	slug := ctx.PathParam("slug")

	v, err := w.Report(ctx, slug)
	if err != nil {
		if he, ok := err.(httpx.Error); ok && he.Code == 429 && ex.IsHTMX() { //nolint:errorlint // unwrapped
			ex.SetStatus(200)

			said := "Already counted, thank you"
			if w.sent.wasTaken(ex.IP + "|" + w.serviceSlug(slug)) {
				said = "Taken back. Try again in a few minutes"
			}

			return httpx.HTML([]byte(`<span class="pill plain" role="status">` + said + `</span>`)), nil
		}

		return w.fail(ctx, err)
	}

	if ex.IsHTMX() {
		ex.SetStatus(200)

		return httpx.HTML(countedFragment(v.Def.Slug)), nil
	}

	// A report from the page of a named alias goes back to that page.
	return response.Redirect{URL: "/is-" + w.backTo(slug, v) + "-down?reported=1"}, nil
}

func (w *Web) suggest(ctx *gofr.Context) (any, error) {
	// A form of an older page: an app is added at /add now.
	if w.SitesOn() {
		return response.Redirect{URL: "/add"}, nil
	}

	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	name := oneLine(ex.Form.Get("name"), 0)
	link := oneLine(ex.Form.Get("url"), 0)

	if name == "" || len(name) > 120 || len(link) > 500 {
		return w.fail(ctx, httpx.BadRequest("Please give the service a name (up to 120 characters)."))
	}

	if link != "" {
		if u, err := url.Parse(link); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return w.fail(ctx, httpx.BadRequest("That link does not look like a web address."))
		}
	}

	if _, took := withoutSecrets(issueForm{Name: name, Link: link}); took {
		return w.fail(ctx, httpx.BadRequest("Nothing was sent: part of it looked like a key or a card number. Leave that out and send it again."))
	}

	if !w.suggestLimit.Allow(ex.IP) {
		return w.fail(ctx, httpx.TooMany("That is a lot of suggestions. Please try again in an hour."))
	}

	// It joins the list of what people report: a missing website.
	if w.Issues != nil {
		err := w.saveIssue(ctx, store.Issue{At: w.Now(), About: aboutWebsite, Name: name, Link: link}, "service_suggested")
		if he, ok := err.(httpx.Error); ok { //nolint:errorlint // httpx.Error is returned unwrapped
			return w.fail(ctx, he)
		}

		if err != nil {
			ctx.Logger.Errorf("save suggestion: %v", err)

			return w.fail(ctx, err)
		}
	}

	if w.Issues == nil {
		w.track(ex, "", "service_suggested", nil)
	}

	return response.Redirect{URL: "/tools?suggested=1#suggest"}, nil
}

// ingest accepts probe results from a ROLE=probe instance in another region.
// The request is signed with INGEST_SECRET; without the secret configured
// the endpoint refuses everything.
func (w *Web) ingest(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	now := w.Now()
	stamp, sig := ex.Header.Get(sched.HeaderTimestamp), ex.Header.Get(sched.HeaderSignature)

	if err := sched.Verify(w.IngestSecret, stamp, sig, ex.Body, now); err != nil {
		return nil, httpx.Unauthorized(err.Error())
	}

	// The signature verifies for the whole window, so it is taken once. It is
	// remembered only after it verified: a forged request cannot use up the
	// memory or block the real one.
	ts, _ := strconv.ParseInt(stamp, 10, 64)

	switch ok, full := w.ingestSeen.take(sig, time.Unix(ts, 0).Add(sched.SignatureWindow), now); {
	case full:
		return nil, httpx.TooMany("too many ingest requests; try again shortly")
	case !ok:
		return nil, httpx.Unauthorized("request already received")
	}

	var batch sched.Batch
	if err := json.Unmarshal(ex.Body, &batch); err != nil {
		return nil, httpx.BadRequest("bad JSON")
	}

	c := w.Config.Get().Catalog
	n := 0

	for _, wire := range batch.Results {
		// Results for a monitor this instance does not know are dropped: the
		// two catalogs are out of step, and guessing would corrupt history.
		if c.Monitor(wire.MonitorID) == nil {
			continue
		}

		// So is a result stamped outside what a probe instance can honestly
		// send. The engine keeps the half hour before a monitor's newest
		// result, so one from the future would empty its window.
		if wire.At.After(now.Add(ingestSkew)) || wire.At.Before(now.Add(-ingestMaxAge)) {
			continue
		}

		r := wire.Result()
		w.Engine.Ingest(r)

		if w.Writer != nil {
			w.Writer.Add(r)
		}

		n++
	}

	ex.SetStatus(200)

	return map[string]int{"accepted": n, "dropped": len(batch.Results) - n}, nil
}
