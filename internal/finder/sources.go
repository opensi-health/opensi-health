package finder

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// OpenRouterURL is OpenRouter's public list of the companies that serve
// models through it. A new model provider shows up here first. Only names
// and domains are taken from it, to look up; never a status.
const OpenRouterURL = "https://openrouter.ai/api/v1/providers"

// OpenRouter reads that list. The category and the AI test it gives a name
// are guesses, so the names are marked as such.
func OpenRouter(body []byte) ([]Name, error) {
	var l struct {
		Data []struct {
			Name    string `json:"name"`
			Terms   string `json:"terms_of_service_url"`
			Privacy string `json:"privacy_policy_url"`
			Status  string `json:"status_page_url"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &l); err != nil || len(l.Data) == 0 {
		return nil, fmt.Errorf("OpenRouter's list has changed its shape: %v", err)
	}

	var out []Name

	for _, p := range l.Data {
		for _, raw := range []string{p.Terms, p.Privacy, p.Status} {
			if d := company(raw); d != "" {
				out = append(out, Name{Name: p.Name, Domain: d, Category: catalog.CatInference, Test: "A", Guessed: true})

				break
			}
		}
	}

	return out, nil
}

// shared are hosts where a company's page may live that are not its own.
var shared = map[string]bool{"notion.site": true, "notion.so": true, "google.com": true, "github.com": true, "github.io": true, "aliyuncs.com": true, "amazonaws.com": true, "statuspage.io": true, "openrouter.ai": true, "gitbook.io": true, "termly.io": true, "iubenda.com": true, "vercel.app": true}

// company is the domain of an address without its first labels:
// "docs.acme.ai" is acme.ai. "" for a host many companies share.
func company(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}

	parts := strings.Split(strings.ToLower(u.Hostname()), ".")
	n := 2

	if len(parts) > 2 && len(parts[len(parts)-1]) == 2 {
		switch parts[len(parts)-2] {
		case "co", "com", "net", "org", "ac":
			n = 3 // acme.co.uk
		}
	}

	if len(parts) < n {
		return ""
	}

	d := strings.Join(parts[len(parts)-n:], ".")
	if shared[d] {
		return ""
	}

	return d
}

// Merge adds the names of more that list does not have, by slug and domain.
// What a person wrote in list wins.
func Merge(list, more []Name) []Name {
	have := map[string]bool{}
	for _, n := range list {
		have[Slug(n.Name)], have[n.Domain] = true, true
	}

	for _, n := range more {
		if s := Slug(n.Name); s != "" && !have[s] && !have[n.Domain] {
			have[s], have[n.Domain] = true, true

			list = append(list, n)
		}
	}

	sort.SliceStable(list, func(i, j int) bool { return Slug(list[i].Name) < Slug(list[j].Name) })

	return list
}
