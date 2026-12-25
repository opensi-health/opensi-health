package web

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// Charts are static SVG, complete without JavaScript. With JavaScript, the
// small script in static/charts.js reads the data below and shows a
// crosshair and the exact values under the pointer.

// hover is what a chart hands to the script: where each point sits (as
// fractions of the chart's width and height) and what to say about it.
type hover struct {
	X      []float64   `json:"x"`      // 0..1 from the left
	Y      [][]float64 `json:"y"`      // per series: 0..1 from the top
	Label  []string    `json:"label"`  // one per point
	Value  [][]string  `json:"value"`  // per series: one per point
	Name   []string    `json:"name"`   // per series
	Colour []string    `json:"colour"` // per series
}

// The colours of a chart's lines, as look.css names them. The hex is for a
// page that still loads app.css, which does not.
const (
	lineA = "var(--line-a, #2F6B5E)"
	lineB = "var(--line-b, #9DBFB5)"
)

func (h hover) String() string {
	if len(h.X) == 0 {
		return ""
	}

	b, err := json.Marshal(h)
	if err != nil {
		return ""
	}

	return string(b)
}

func round(f float64) float64 { return math.Round(f*10000) / 10000 }

func stampFor(span time.Duration, t time.Time) string {
	if span > 36*time.Hour {
		return t.UTC().Format("2 Jan, 15:04 UTC")
	}

	return t.UTC().Format("15:04 UTC")
}

// TTFTHoverFew is TTFTHover for a chart of a few calls (Chart.Few): one
// series, the time measured, with no percentile named.
func TTFTHoverFew(pts []engine.Pt, now time.Time) string {
	if len(pts) < 2 {
		return ""
	}

	var top float64
	for _, p := range pts {
		top = math.Max(top, p.P95)
	}

	scale := niceCeil(top * 1.15)
	t0, t1 := ttftEnds(pts, now)
	span := t1.Sub(t0)

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{"First token"}, Colour: []string{lineA}}

	for _, p := range pts {
		h.X = append(h.X, round(p.At.Sub(t0).Seconds()/span.Seconds()))
		h.Y[0] = append(h.Y[0], round((219-p.P50/scale*218)/220))
		h.Label = append(h.Label, stampFor(span, p.At))
		h.Value[0] = append(h.Value[0], fmt.Sprintf("%.0f ms", p.P50))
	}

	return h.String()
}

// TTFTHover describes the points of the TTFT chart drawn by TTFTChart.
func TTFTHover(pts []engine.Pt, now time.Time) string {
	if len(pts) < 2 {
		return ""
	}

	var top float64
	for _, p := range pts {
		top = math.Max(top, p.P95)
	}

	scale := niceCeil(top * 1.15)
	t0, t1 := ttftEnds(pts, now)
	span := t1.Sub(t0)

	h := hover{Y: make([][]float64, 2), Value: make([][]string, 2), Name: []string{"p50", "p95"}, Colour: []string{lineA, lineB}}

	for _, p := range pts {
		h.X = append(h.X, round(p.At.Sub(t0).Seconds()/span.Seconds()))
		h.Y[0] = append(h.Y[0], round((219-p.P50/scale*218)/220))
		h.Y[1] = append(h.Y[1], round((219-p.P95/scale*218)/220))
		h.Label = append(h.Label, stampFor(span, p.At))
		h.Value[0] = append(h.Value[0], fmt.Sprintf("%.0f ms", p.P50))
		h.Value[1] = append(h.Value[1], fmt.Sprintf("%.0f ms", p.P95))
	}

	return h.String()
}

// sparkPoints lays a sparkline out in a 200x40 box. It is shared by the
// drawing and by the hover data, so the two can never disagree.
func sparkPoints(vals []float64, kind string) (xs, ys []float64, idx []int) {
	lo, hi := math.Inf(1), math.Inf(-1)

	for _, v := range vals {
		if math.IsNaN(v) {
			continue
		}

		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}

	if math.IsInf(lo, 1) || len(vals) < 2 {
		return nil, nil, nil
	}

	// Keep a calm line calm: a few milliseconds of jitter should not fill
	// the whole height.
	span := hi - lo

	floor := hi * 0.5
	if kind != "ttft" {
		floor = 0.05
	}

	if span < floor {
		lo = (hi+lo)/2 - floor/2
		span = floor
	}

	for i, v := range vals {
		if math.IsNaN(v) {
			continue
		}

		f := (v - lo) / span
		if kind != "ttft" {
			f = 1 - f
		}

		xs = append(xs, float64(i)*200/float64(len(vals)-1))
		ys = append(ys, 32-f*24)
		idx = append(idx, i)
	}

	return xs, ys, idx
}

// SparkHover describes a 24-hour sparkline: one point per hour.
func SparkHover(vals []float64, kind string, end time.Time, step time.Duration) string {
	xs, ys, idx := sparkPoints(vals, kind)
	if len(xs) == 0 {
		return ""
	}

	end = end.UTC()
	name, colour := "p95 first token", lineA

	if kind != "ttft" {
		name = "success"
	}

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{name}, Colour: []string{colour}}

	for k, i := range idx {
		from := end.Add(-time.Duration(len(vals)-i) * step)

		h.X = append(h.X, round(xs[k]/200))
		h.Y[0] = append(h.Y[0], round(ys[k]/40))
		h.Label = append(h.Label, from.Format("15:04")+"–"+from.Add(step).Format("15:04 UTC"))

		if kind == "ttft" {
			h.Value[0] = append(h.Value[0], fmt.Sprintf("%.0f ms", vals[i]))
		} else {
			h.Value[0] = append(h.Value[0], engine.Pct(vals[i]))
		}
	}

	return h.String()
}

// DriftHover describes the drift trend: one point per evaluation run.
func DriftHover(trend []float64) string {
	xs, ys, idx := sparkPoints(trend, "success")
	if len(xs) == 0 {
		return ""
	}

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{"score"}, Colour: []string{lineA}}

	for k, i := range idx {
		h.X = append(h.X, round(xs[k]/200))
		h.Y[0] = append(h.Y[0], round(ys[k]/40))

		ago := len(trend) - 1 - i

		switch ago {
		case 0:
			h.Label = append(h.Label, "Latest run")
		case 1:
			h.Label = append(h.Label, "1 run ago")
		default:
			h.Label = append(h.Label, fmt.Sprintf("%d runs ago", ago))
		}

		h.Value[0] = append(h.Value[0], fmt.Sprintf("%.1f", trend[i]))
	}

	return h.String()
}

// SuccessHover describes the success-rate chart of an incident.
func SuccessHover(inc *incident.Incident) string {
	s := inc.Detail.Series

	// No hover percentage for a step that was never a success rate.
	if len(s) < 2 || inc.FromOfficial() {
		return ""
	}

	t0, t1 := s[0].At, s[len(s)-1].At
	span := t1.Sub(t0)

	if span <= 0 {
		return ""
	}

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{"success"}, Colour: []string{lineA}}

	if inc.ServerCheck() {
		h.Name[0] = "answered"
	}

	for _, p := range s {
		h.X = append(h.X, round(p.At.Sub(t0).Seconds()/span.Seconds()))
		h.Y[0] = append(h.Y[0], round((179-p.Success*177)/180))
		h.Label = append(h.Label, stampFor(span, p.At))
		h.Value[0] = append(h.Value[0], fmt.Sprintf("%.0f%%", p.Success*100))
	}

	return h.String()
}
