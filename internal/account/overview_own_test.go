package account

import (
	"strings"
	"testing"
)

// The overview counts a team's own services, puts one that does not answer
// first. On an instance without My services it says nothing of them.
func TestTheOverviewSaysHowOnesOwnServicesDo(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	r.add(cookie, "Shop", "https://shop.example.com/")
	r.add(cookie, "Docs", "https://docs.example.com/")
	r.check()

	page := r.pages(cookie, "/app")
	contains(t, page, `Your own services</span><span class="v">2</span>`)

	if strings.Contains(page, "own-down") || strings.Contains(page, "#add-service") {
		t.Error("the overview has a service that answers as one that does not, or asks again for what is done")
	}

	r.sites.down["https://shop.example.com/"] = true
	for range 10 {
		r.check()
	}

	contains(t, r.pages(cookie, "/app"), `id="own-down" href="/app/services"`, "1 of your own 2 services is not answering", "<small>Shop</small>", "<small>1 not answering</small>")

	r.h.d.My = nil

	if page := r.pages(cookie, "/app"); strings.Contains(page, "own services") {
		t.Error("without My services the overview speaks of them")
	}
}
