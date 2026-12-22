package official

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// saidEvery is how many readings apart an open incident's words are read
// again.
const saidEvery = 5

// saidIn finds, in a page's incident list, the incident of that title that
// began at started, open or closed as asked, and returns what the page wrote
// in its updates.
func saidIn(body []byte, title string, started time.Time, open bool) probe.Words {
	var doc struct {
		Page struct {
			URL string `json:"url"`
		} `json:"page"`
		Incidents []struct {
			incident
			ID        string `json:"id"`
			Shortlink string `json:"shortlink"`
			Updates   []struct {
				Body      string `json:"body"`
				CreatedAt string `json:"created_at"`
				DisplayAt string `json:"display_at"`
			} `json:"incident_updates"`
		} `json:"incidents"`
	}

	if json.Unmarshal(body, &doc) != nil {
		return probe.Words{}
	}

	for _, inc := range doc.Incidents {
		// A whole platform's title may open with the components' names.
		if (inc.Name != title && !strings.HasSuffix(title, ": "+inc.Name)) || inc.open() != open {
			continue
		}

		from := inc.started()
		if !started.IsZero() && (from.Sub(started) > sameStart || started.Sub(from) > sameStart) {
			continue
		}

		link := inc.Shortlink
		if !strings.HasPrefix(link, "https://") && strings.HasPrefix(doc.Page.URL, "https://") && inc.ID != "" {
			link = strings.TrimRight(doc.Page.URL, "/") + "/incidents/" + inc.ID
		}

		out := probe.Words{Title: title, Started: from}

		for _, u := range inc.Updates {
			at, _ := time.Parse(time.RFC3339, firstNonEmpty(u.DisplayAt, u.CreatedAt))
			out.Updates = append(out.Updates, probe.Said{At: at.UTC(), Text: strings.TrimSpace(plain(u.Body)), URL: httpsOnly(link)})
		}

		return out
	}

	return probe.Words{}
}

func httpsOnly(link string) string {
	if strings.HasPrefix(link, "https://") {
		return link
	}

	return ""
}

// feedWords is what a feed wrote in the entries of one incident.
func feedWords(items []feedItem, newest feedItem) probe.Words {
	out := probe.Words{Title: strings.TrimSpace(spaceRE.ReplaceAllString(newest.Title, " "))}

	for _, it := range items {
		if it.key() != newest.key() {
			continue
		}

		if at := it.when(); !at.IsZero() && (out.Started.IsZero() || at.Before(out.Started)) {
			out.Started = at
		}

		out.Updates = append(out.Updates, probe.Said{
			At:   it.when(),
			Text: strings.TrimSpace(plain(it.Description + " " + it.Summary + " " + it.Content)),
			URL:  httpsOnly(firstNonEmpty(strings.TrimSpace(it.Link.Text), it.Link.Href)),
		})
	}

	return out
}
