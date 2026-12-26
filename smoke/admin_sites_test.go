package smoke

import (
	"os"
	"strings"
	"testing"
)

// Enter in a website's name on Admin's Sites page saves that row's name, and
// presses no other row's button. The page is there only with SITES_PUBLIC on.
func TestAdminSitesEnter(t *testing.T) {
	if os.Getenv("SMOKE_PUBLIC_SITES") != "1" {
		t.Skip("no website is added in public here; `bash smoke/run.sh --public-sites` runs this test")
	}

	need(t)

	p := open(t)
	p.signIn(adminEmail)
	p.goTo("/admin/sites")

	const first, third = "smoke-site1.example.com", "smoke-site3.example.com"

	row := func(host string) string { return `#new form.op:has(input[name="name:` + host + `"])` }
	reviewed := func() float64 { return p.num(`document.querySelectorAll("#new .op .pill-ok").length`) }

	if n := p.num(`document.querySelectorAll("#new form.op").length`); n != 6 || reviewed() != 0 {
		fatalf(t, "/admin/sites: %v rows, %v looked at, want 6 new ones", n, reviewed())
	}

	p.click("/admin/sites: give the third a name", row(third)+` summary`)
	p.fill("/admin/sites: the name", row(third)+` input.in`, "Third Site")
	p.enter("/admin/sites: Enter in the name", row(third)+` input.in`)

	if got := p.text(row(third)); !strings.Contains(got, "Called “Third Site”") {
		failf(t, "/admin/sites: after Enter the third row is %q, want its name saved", got)
	}

	if got := p.text(row(first)); strings.Contains(got, "Third Site") || reviewed() != 1 {
		failf(t, "/admin/sites: Enter in the third row changed %v rows; the first is %q", reviewed(), got)
	}

	// The boxes still belong to the buttons under the list.
	p.click("/admin/sites: pick the first", row(first)+` input[type=checkbox]`)
	if st := p.clickThrough("/admin/sites: the picked ones look fine", `#bulk-new button[value="keep"]`); st != 200 {
		failf(t, "/admin/sites: the bulk button answers %d", st)
	}

	if reviewed() != 2 {
		failf(t, "/admin/sites: after the bulk button %v rows are looked at, want 2", reviewed())
	}

	p.page("admin: websites after a name and a pick")
	p.clean("/admin/sites")
}
