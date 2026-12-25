package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The endpoint answers for the key's own team, keeps the answer out of every
// cache, and counts as a call like any other.
func TestMineIsTheKeysOwnTeams(t *testing.T) {
	f := newFixture(t)
	f.acc = Access{TeamID: 5, Plan: "pro"}

	var asked []Access

	f.Mine = func(_ context.Context, acc Access) (any, error) {
		asked = append(asked, acc)

		return []map[string]string{{"name": "Checkout", "state": "answering"}}, nil
	}

	if _, code, _ := f.get(t, f.mine, "", nil, nil); code != 401 || len(asked) != 0 {
		t.Fatalf("without a key: %d, asked %v", code, asked)
	}

	out, code, ex := f.get(t, f.mine, "good", nil, nil)
	if b, _ := json.Marshal(out); code != 200 || !strings.Contains(string(b), "Checkout") {
		t.Fatalf("with a key: %d, %v", code, out)
	}

	if len(asked) != 1 || asked[0].TeamID != 5 || asked[0].Plan != "pro" {
		t.Fatalf("asked for %+v", asked)
	}

	if got := ex.ResponseHeader("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
}

// The document lists the endpoint exactly where it is on, and its schema
// promises neither a status nor uptime.
func TestTheDocumentListsMineWhereItIsOn(t *testing.T) {
	f := newFixture(t)

	doc := func() string {
		b, err := json.Marshal(f.Spec())
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	if d := doc(); strings.Contains(d, "/my/services") || strings.Contains(d, "OwnService") {
		t.Error("the document lists it while it is off")
	}

	f.Mine = func(context.Context, Access) (any, error) { return nil, nil }

	if d := doc(); !strings.Contains(d, `"/my/services"`) || !strings.Contains(d, `"$ref":"#/components/schemas/OwnService"`) {
		t.Error("the document does not list it while it is on")
	}

	own, _ := json.Marshal(f.Spec()["components"].(obj)["schemas"].(obj)["OwnService"])
	for _, word := range []string{"uptime", `"status"`, "operational"} {
		if strings.Contains(string(own), word) {
			t.Errorf("the schema says %s", word)
		}
	}
}
