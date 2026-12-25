package account

import (
	"strings"
	"testing"
)

// The overview counts a team's own services, puts one that does not answer
// first, and offers to add one while there is none. On an instance without My
// services it says nothing of them.
func TestTheOverviewSaysHowOnesOwnServicesDo(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	contains(t, r.pages(cookie, "/app"), "0 of 3 done", "Watch your own website or API", `href="/app/services#add-service"`)

	r.add(cookie, "Shop", "https://shop.example.com/")
	r.add(cookie, "Docs", "https://docs.example.com/")
	r.check()

	page := r.pages(cookie, "/app")
	contains(t, page, "1 of 3 done", `Your own services</span><span class="v">2</span>`)

	if strings.Contains(page, "own-down") || strings.Contains(page, "Check your own calls") || strings.Contains(page, "#add-service") {
		t.Error("the overview has a service that answers as one that does not, or asks again for what is done")
	}

	r.sites.down["https://shop.example.com/"] = true
	for range 10 {
		r.check()
	}

	contains(t, r.pages(cookie, "/app"), `id="own-down" href="/app/services"`, "1 of your 2 own services is not answering", "<small>Shop</small>", "<small>1 not answering</small>")

	r.h.d.My = nil

	if page := r.pages(cookie, "/app"); strings.Contains(page, "own services") || !strings.Contains(page, "Check your own calls") {
		t.Error("without My services the overview speaks of them")
	}
}
