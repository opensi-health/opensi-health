package smoke

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Screenshots: one PNG per meaningful step and one at every failed
// assertion, in smoke/out/ (SMOKE_OUT to move it), with index.json listing
// them in the order they were taken.

type shotEntry struct {
	File     string `json:"file"`
	Test     string `json:"test"`
	Step     string `json:"step"`
	Path     string `json:"page_url_path"`
	Viewport string `json:"viewport"`
	Status   string `json:"status"`
	Note     string `json:"note"`
}

var shots = struct {
	sync.Mutex
	dir   string
	order int
	list  []shotEntry
	names map[string]int
	last  map[string]*tab // the tab each test touched last
}{names: map[string]int{}, last: map[string]*tab{}}

func shotDir() string {
	if shots.dir == "" {
		shots.dir = os.Getenv("SMOKE_OUT")
		if shots.dir == "" {
			shots.dir = "out"
		}

		_ = os.MkdirAll(shots.dir, 0o755)
	}

	return shots.dir
}

var (
	camel   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	notSlug = regexp.MustCompile(`[^a-z0-9]+`)
)

// slug makes the lower-case, hyphenated part of a file name.
func slug(s string, max int) string {
	s = strings.ToLower(camel.ReplaceAllString(s, "$1-$2"))
	s = strings.Trim(notSlug.ReplaceAllString(s, "-"), "-")

	if len(s) > max {
		s = strings.Trim(s[:max], "-")
	}

	if s == "" {
		s = "step"
	}

	return s
}

func testSlug(t *testing.T) string {
	name, _, _ := strings.Cut(t.Name(), "/")

	return slug(strings.TrimPrefix(name, "Test"), 40)
}

// touched notes that the test is working in this tab, so that a failed
// assertion knows which page to photograph.
func (p *tab) touched() {
	shots.Lock()
	shots.last[p.t.Name()] = p
	shots.Unlock()
}

// shot saves the viewport after a step reached the state it expected.
func (p *tab) shot(step string) { p.capture(step, "pass", "", false) }

// page saves the whole page, for the page sweeps.
func (p *tab) page(step string) { p.capture(step, "pass", "", true) }

func (p *tab) capture(step, status, note string, full bool) {
	ctx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
	defer cancel()

	action := chromedp.CaptureScreenshot()
	if full {
		action = chromedp.FullScreenshot(100)
	}

	png, err := chromedp.Run(ctx, action)
	if err != nil || len(png) == 0 {
		return // a picture is never the reason a test fails
	}

	where, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`location.pathname + location.search + location.hash`))

	shots.Lock()
	defer shots.Unlock()

	test := testSlug(p.t)

	var base string

	if status == "fail" {
		base = "FAIL-" + test + "-" + slug(step, 70)
	} else {
		shots.order++
		base = fmt.Sprintf("%02d-%s-%s", shots.order, test, slug(step, 70))
	}

	shots.names[base]++
	if n := shots.names[base]; n > 1 {
		base = fmt.Sprintf("%s-%d", base, n)
	}

	file := base + ".png"
	if os.WriteFile(filepath.Join(shotDir(), file), png, 0o644) != nil {
		return
	}

	shots.list = append(shots.list, shotEntry{
		File: file, Test: p.t.Name(), Step: step, Path: where,
		Viewport: fmt.Sprintf("%dx%d", p.width, p.height), Status: status, Note: note,
	})

	if b, err := json.MarshalIndent(shots.list, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(shotDir(), "index.json"), append(b, '\n'), 0o644)
	}
}

// failShot photographs the tab the test touched last, as it is right now.
func failShot(t *testing.T, msg string) {
	shots.Lock()
	p := shots.last[t.Name()]
	shots.Unlock()

	if p == nil {
		return // a test of plain HTTP has no page to show
	}

	// The step is what the message names before its first colon.
	step, _, _ := strings.Cut(strings.TrimPrefix(msg, "PRODUCT BUG: "), ": ")

	p.capture(step, "fail", msg, false)
}

// failf is t.Errorf with a picture of the page at that moment.
func failf(t *testing.T, format string, args ...any) {
	t.Helper()

	msg := fmt.Sprintf(format, args...)
	failShot(t, msg)
	t.Error(msg)
}

// fatalf is t.Fatalf with a picture of the page at that moment.
func fatalf(t *testing.T, format string, args ...any) {
	t.Helper()

	msg := fmt.Sprintf(format, args...)
	failShot(t, msg)
	t.Fatal(msg)
}
