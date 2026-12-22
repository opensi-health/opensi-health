package probe

import (
	"encoding/json"
	"slices"
	"time"
)

// Said is one thing a status page wrote about an incident.
type Said struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	URL  string    `json:"url,omitempty"`
}

// Words is what a status page wrote about one of its incidents.
// OfficialState carries it packed into a string, so that the state stays
// comparable.
type Words struct {
	Title   string    `json:"title"`
	Started time.Time `json:"started"`
	Updates []Said    `json:"updates"` // oldest first
}

// How much of an incident's updates is kept.
const (
	SaidMax   = 5    // the newest updates
	SaidRunes = 2000 // characters of each
)

// Pack keeps the newest SaidMax updates, cut to SaidRunes, and gives them as
// a string; "" when there is no update with a text.
func (w Words) Pack() string {
	ups := make([]Said, 0, len(w.Updates))

	for _, u := range w.Updates {
		if u.Text == "" {
			continue
		}

		if r := []rune(u.Text); len(r) > SaidRunes {
			u.Text = string(r[:SaidRunes])
		}

		ups = append(ups, u)
	}

	if len(ups) == 0 {
		return ""
	}

	slices.SortStableFunc(ups, func(a, b Said) int { return a.At.Compare(b.At) })

	if len(ups) > SaidMax {
		ups = ups[len(ups)-SaidMax:]
	}

	w.Updates = ups
	b, _ := json.Marshal(w) // strings and times always marshal

	return string(b)
}

// UnpackWords reads what Pack wrote; "" and anything else give no words.
func UnpackWords(s string) Words {
	var w Words

	if s == "" || json.Unmarshal([]byte(s), &w) != nil {
		return Words{}
	}

	return w
}
