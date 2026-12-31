package web

import (
	"strconv"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/problemdays"
)

// indexNowKey serves the IndexNow key as the protocol asks: a text file that
// holds the key and nothing else.
func (w *Web) indexNowKey(*gofr.Context) (any, error) {
	return httpx.Bytes("text/plain; charset=utf-8", []byte(w.IndexNowKey)), nil
}

// siteProof is a page that holds what a directory asks a site to show, and
// nothing else.
func siteProof(text string) gofr.Handler {
	return func(*gofr.Context) (any, error) {
		return httpx.Bytes("text/plain; charset=utf-8", []byte(text)), nil
	}
}

// llms serves /llms.txt: the site described for an assistant that answers a
// question such as "is OpenAI down", in the format of llmstxt.org (a heading,
// a summary in a block quote, then sections of links, each with one line of
// description). Each service line carries the answer at this moment, so an
// assistant that reads only this file can still answer, and knows which page
// holds the detail. It names the status page of every service with a source,
// which may be one the sitemap leaves out (index_rules.go), and of the other
// pages only those the sitemap lists.
func (w *Web) llms(ctx *gofr.Context) (any, error) {
	s := w.Engine.Snapshot().Public()

	var b strings.Builder

	b.WriteString("# OpenSI Health\n\n")
	b.WriteString("> Independent, live status of Super Intelligence (AI) services: model APIs, gateways, inference platforms and apps. " + besides(s) +
		"OpenSI stands for Open Super Intelligence. " + w.whatWeDo(s) + " Each page says which of these it shows.\n\n")

	detail := w.figuresShown(s) + "incidents and the official notice"

	b.WriteString("The answers below are the readings at the moment this file was requested. A page address gives the detail: " + detail + ". " +
		"When a check of ours and the official page do not agree, the page says so in one sentence. How each number is made is on the methodology page.\n\n")

	w.llmsAPI(&b, w.page("", "", "/").Can(account.FeatureAPI))

	b.WriteString("## Live status by service\n\n")

	for i, v := range s.Services {
		if big(v) && (i == 0 || !big(s.Services[i-1])) {
			b.WriteString("\n## Live status of other big services\n\n")
		}

		if !present(v) || noSource(v) {
			continue
		}

		read := ReadAt(v)
		if read != "" {
			read = " (" + read + ")"
		}

		answer := answerFor(v, v.Def.Name, s.MonitoringDegraded)
		covers := coversBeside(v, answer)

		b.WriteString("- [" + v.Def.Name + " status](" + w.BaseURL + "/status/" + v.Def.Slug + "): " +
			answer + read + ". " + covers + "Source: " + checkedBy(v) + ".\n")
	}

	b.WriteString("\n## Questions these pages answer\n\n")
	b.WriteString("- [Is a service down right now?](" + w.BaseURL + "/): the home page answers for every Super Intelligence service we track; `/is-{service}-down` answers for one, for example " + w.BaseURL + "/is-chatgpt-down\n")
	if w.PrivateChecks != nil {
		b.WriteString("- [Is my own website or API down?](" + w.BaseURL + "/watch): one check at once with no account; with a free one we check again on a schedule and send an alert when it stops answering\n")
		b.WriteString("- [Connect your SI](" + w.BaseURL + AIPath + "): how to add this site to Claude, ChatGPT, Cursor and other apps\n")
	}

	b.WriteString("- [Outages and incidents](" + w.BaseURL + "/incidents): each incident with its start, its end and what was affected\n")
	if y, err := problemdays.Load(); err == nil {
		b.WriteString("- [Claude and ChatGPT problem days](" + w.BaseURL + problemDaysPath + "): every day of " + strconv.Itoa(y.Year) + " up to " +
			y.Through.Format("2 January") + " on which either company posted a problem, with a link to its own notice\n")
	}
	b.WriteString("- [Is it down, a limit, or me?](" + w.BaseURL + downOrMePath + "): what common error messages of Claude and OpenAI likely mean, with the company's own page for each\n")
	b.WriteString("- [Who uses whom](" + w.BaseURL + "/map): which services use or can use which provider, by published words, and which of them name it as the cause of a problem\n")
	b.WriteString("- [All services by kind](" + w.BaseURL + "/tools): the directory of every service we watch\n")

	has := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		has[p] = true
	}

	if has["/fastest-llm-api"] {
		b.WriteString("- [Fastest LLM API right now](" + w.BaseURL + "/fastest-llm-api): time to first token, ranked, from real calls\n")
	}

	if has["/drift"] {
		b.WriteString("- [Did a model change?](" + w.BaseURL + "/drift): a fixed set of questions asked again each week, and the score of each model\n")
	}

	b.WriteString("\n## How it works\n\n")
	b.WriteString("- [Methodology](" + w.BaseURL + "/methodology): what we check, how often, and the rule behind each status\n")
	b.WriteString("- [About](" + w.BaseURL + "/about): who makes this and why\n")

	b.WriteString("\n## Guides\n\n")

	p := w.page("", "", "/")
	for _, k := range []howtoKind{guideKind, useCaseKind} {
		// One page lists both kinds.
		if k.Path == guideKind.Path {
			b.WriteString("- [" + k.Name + "](" + w.BaseURL + k.Path + "): " + k.Lead + "\n")
		}

		for _, h := range k.usable(w, p) {
			b.WriteString("- [" + h.Name + "](" + w.BaseURL + k.Path + "/" + h.Slug + "): " + h.Problem + "\n")
		}
	}

	b.WriteString("\n## Optional\n\n")
	b.WriteString("- [Incident feed](" + w.BaseURL + "/rss/incidents.xml): RSS of new incidents\n")
	b.WriteString("- [Sitemap](" + w.BaseURL + "/sitemap.xml): the pages we offer search engines\n")

	return httpx.Bytes("text/plain; charset=utf-8", []byte(b.String())), nil
}

// figuresShown names the figures of model calls that some status page has now,
// each followed by a comma: none while no model call runs, and none for a page
// that has too few calls for one.
func (w *Web) figuresShown(s *engine.Snapshot) string {
	if calledCount(s, w.Config.Get().Cost) == 0 {
		return ""
	}

	uptime, first := "", ""

	for _, v := range s.Services {
		if !present(v) || reachOnly(v) {
			continue
		}

		if v.HasUptime || v.Has90d {
			uptime = "uptime, "
		}

		if v.P95Hour > 0 {
			first = "time to first token, "
		}
	}

	return uptime + first
}

// coversBeside is pageCovers beside an answer: an answer that names the part
// of the page we read has said it.
func coversBeside(v *engine.Service, answer string) string {
	if part := v.Def.OfficialPart(); part != "" && strings.Contains(answer, part) {
		return ""
	}

	return pageCovers(v)
}

// pageCovers says what the official page behind an answer reports on, when
// that is not exactly the service, as a sentence with a space after it.
func pageCovers(v *engine.Service) string {
	if v.Def.Official == nil || v.Def.Official.Covers == "" {
		return ""
	}

	return "The official page we read is for " + v.Def.Official.Covers + ". "
}
