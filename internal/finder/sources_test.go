package finder

import "testing"

func TestOpenRoutersListGivesNamesOnly(t *testing.T) {
	got, err := OpenRouter([]byte(`{"data":[
	 {"name":"Acme","terms_of_service_url":"https://docs.acme.ai/terms","status_page_url":"https://status.other.com/"},
	 {"name":"Shared","privacy_policy_url":"https://acme.notion.site/p"},
	 {"name":"Brit","privacy_policy_url":"https://www.brit.co.uk/p"},
	 {"name":"None"}]}`))
	if err != nil || len(got) != 2 || got[0].Domain != "acme.ai" || got[1].Domain != "brit.co.uk" || got[0].Test != "A" {
		t.Errorf("%+v %v", got, err)
	}

	if _, err := OpenRouter([]byte(`{"providers":[]}`)); err == nil {
		t.Error("another shape was taken for an empty list")
	}

	all := Merge([]Name{{Name: "Acme AI", Domain: "acme.ai", Test: "B"}}, got)
	if len(all) != 2 || all[0].Test != "B" {
		t.Errorf("merged: %+v", all)
	}
}
