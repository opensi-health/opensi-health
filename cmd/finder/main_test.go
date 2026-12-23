package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/finder"
)

func TestParseNames(t *testing.T) {
	good, err := parseNames(strings.NewReader("name,domain,category,ai_test,whole\n# a note\nZed,zed.dev,coding,A,yes\nAcme,ACME.ai,,,\n"))
	if err != nil || len(good) != 2 || good[0].Domain != "acme.ai" || good[1].Test != "A" || !good[1].Whole || good[0].Whole {
		t.Errorf("%+v %v", good, err)
	}

	const head = "name,domain,category,ai_test,whole\n"

	for _, bad := range []string{"", "name,domain\n", "name,domain,category,ai_test\n", head + "A B,x.ai,shoes,,\n", head + "Acme,x.ai,,D,\n",
		head + "Acme,x.ai,,,\nacme,y.ai,,,\n", head + "Acme,,,,\n", head + "Acme,x.ai,,,no\n", head + "Acme,x.ai,,,true\n"} {
		if _, err := parseNames(strings.NewReader(bad)); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// The list that ships is one the command takes, and holds no company the
// catalog already has.
func TestTheShippedNames(t *testing.T) {
	list, err := readNames("../../data/finder/names.csv")
	if err != nil || len(list) < 100 {
		t.Fatalf("%d names, %v", len(list), err)
	}

	c, _, err := embedded()
	if err != nil {
		t.Fatal(err)
	}

	platforms := []string{"CoreWeave", "Databricks", "Gcore", "Grafana Cloud", "Hetzner", "PagerDuty", "Salesforce", "Scaleway"}

	for _, n := range list {
		if slices.Contains(platforms, n.Name) && !n.Whole {
			t.Errorf("%s is not marked as a whole platform", n.Name)
		}

		if v := c.Resolve(finder.Slug(n.Name)); v != nil {
			t.Errorf("%s is in the catalog, as %s", n.Name, v.Slug)
		}
	}

	if _, err := readDeclined("../../data/finder/declined.csv"); err != nil {
		t.Error(err)
	}
}

// A declined name is not looked up, from our list or from OpenRouter's.
func TestADeclinedNameIsLeftOut(t *testing.T) {
	no, err := parseDeclined(strings.NewReader("name,why\n# a note\nAcme AI,asked not to be listed\nZed,\n"))
	if err != nil {
		t.Fatal(err)
	}

	more, err := finder.OpenRouter([]byte(`{"data":[{"name":"Acme AI","terms_of_service_url":"https://acme.ai/t"},{"name":"Zed","terms_of_service_url":"https://zed.dev/t"},{"name":"Other","terms_of_service_url":"https://other.ai/t"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	got := without(finder.Merge([]finder.Name{{Name: "Zed", Domain: "zed.dev"}}, more), no)
	if len(got) != 1 || got[0].Name != "Other" {
		t.Errorf("%+v", got)
	}

	for _, bad := range []string{"", "name\nAcme\n", "name,why\n,no name\n", "name,why\nAcme\n"} {
		if _, err := parseDeclined(strings.NewReader(bad)); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// What a run writes keeps the services an earlier one added, and loads with
// the catalog that ships.
func TestARunLeavesTheWholeFoundFile(t *testing.T) {
	_, files, err := embedded()
	if err != nil {
		t.Fatal(err)
	}

	files[finder.FoundFile] = []byte("# Found before.\n\n- {slug: found-earlier, name: Found Earlier, short: Earlier, product: Earlier, category: app, official: {format: rss, url: \"https://status.earlier.example/history.rss\"}}\n")

	rep := &finder.Report{Ready: []finder.Result{{Name: finder.Name{Name: "Found Now"}, Slug: "found-now", Category: "app", Format: "rss", URL: "https://status.now.example/history.rss", Page: "https://status.now.example"}}}

	left, err := leave(rep, files)
	if err != nil {
		t.Fatal(err)
	}

	got := string(left["zz_found.yaml"])
	if !strings.Contains(got, "found-earlier") || !strings.Contains(got, `"found-now"`) {
		t.Errorf("zz_found.yaml:\n%s", got)
	}

	if strings.Contains(string(left["found.yaml"]), "found-earlier") {
		t.Errorf("found.yaml is this run's only:\n%s", left["found.yaml"])
	}
}
