package ask

import (
	"strings"
	"testing"
)

func TestAC8AnAddressIsToldFromAQuestion(t *testing.T) {
	for text, want := range map[string]string{
		"myapp.com": "myapp.com", "https://myapp.com/x": "myapp.com", " MyApp.com ": "myapp.com", "www.myapp.com": "www.myapp.com", "myapp.com:8443/a?b=c#d": "myapp.com",
		"openai.com": "openai.com", "api.my-app.co.uk/v1/health": "api.my-app.co.uk", "myapp.vercel.app": "myapp.vercel.app", "müller.de": "müller.de", "myapp.com.": "myapp.com",
		"http://localhost:3000": "localhost", "https://10.0.0.1/": "10.0.0.1", // the box for websites says what is wrong with these

		"is myapp.com down?": "", "myapp.com is slow": "", "myapp": "", "claude": "", "529": "", "5.5": "", "gpt-5.5": "", "v2.1.0": "", "claude-opus-5.5": "", "node.js": "",
		"invalid_request.error": "", "openai.RateLimitError": "", "main.go:12": "", "...": "", "a..com": "", ".com": "", "com": "", "co.uk": "", "me@myapp.com": "", "ftp://myapp.com": "",
		"10.0.0.1": "", "": "", "-myapp.com": "", "<b>.com": "", "javascript:alert(1)": "", "myapp.com\nIs it down?": "",
	} {
		if got, ok := hostOf(text); got != want || ok != (want != "") {
			t.Errorf("%q is %q (%v), want %q", text, got, ok, want)
		}
	}
}

func TestAC8AnAddressCostsNothingAndIsNoQuestion(t *testing.T) {
	f := opened(t)
	calls := len(f.gw.requests())
	v := f.visitor("203.0.113.9")

	for range 5 {
		for _, q := range []string{"openai.com", "https://platform.openai.com/docs?x=1", "www.openai.com"} {
			code, r := v.ask(t, q)
			if code != 200 || !r.OK || r.Watch || r.A != openaiNow || len(r.Now) != 1 || r.Now[0].Href != "/status/openai" || r.Next != "ask" {
				t.Fatalf("%s: %d %+v", q, code, r)
			}
		}
	}

	// A service we know and hold no reading of is not said to work.
	if _, r := v.ask(t, "replicate.com"); r.Watch || !strings.Contains(r.A, "no reading of Replicate") {
		t.Errorf("replicate.com: %+v", r)
	}

	v.h.Watch = true

	for _, q := range []string{"myapp.com", "https://myapp.com/x"} {
		if code, r := v.ask(t, q); code != 200 || !r.OK || !r.Watch || r.A != "" {
			t.Errorf("%s: %d %+v", q, code, r)
		}
	}

	if n := len(f.gw.requests()); n != calls || len(v.jar) != 0 {
		t.Errorf("%d calls, cookies %v", n-calls, v.jar)
	}

	if code, r := v.ask(t, "Is Claude down?"); code != 200 || r.A == "" {
		t.Errorf("the free question is gone: %d %+v", code, r)
	}

	// After it, and with the chat away, an address works as before.
	f.gw.set(deny(402, ""))

	if code, _ := f.visitor("198.51.100.4").ask(t, "Is Claude down?"); code != 503 {
		t.Fatalf("the gateway refused and the visitor got %d", code)
	}

	if _, r := v.ask(t, "openai.com"); r.A != openaiNow || r.Open {
		t.Errorf("a listed address while away: %+v", r)
	}

	if _, r := v.ask(t, "myapp.com"); !r.Watch {
		t.Errorf("an address of one's own while away: %+v", r)
	}

	// Another site's page can't use it either.
	v.head = map[string]string{"Sec-Fetch-Site": "cross-site"}
	if code, _ := v.ask(t, "openai.com"); code != 403 {
		t.Errorf("from another site: %d", code)
	}
}

func TestAC8AnAddressInAQuestion(t *testing.T) {
	s := sources(t)

	if f := s.Find("is openai.com down?", nil); len(f.Services) != 1 || f.Services[0].Slug != "openai" || strings.Join(f.Lead, " ") != openaiNow {
		t.Errorf("a listed one: %+v %q", f.Services, f.Lead)
	}

	if f := s.Find("is myapp.com down?", nil); len(f.Services) != 0 || strings.Join(f.Lead, " ") != "We don’t watch myapp.com, so we have no reading of it." {
		t.Errorf("another: %+v %q", f.Services, f.Lead)
	}

	s.Watch = true
	if f := s.Find("is myapp.com down?", nil); !strings.Contains(strings.Join(f.Lead, " "), "Type only its address") {
		t.Errorf("where we can check it: %q", f.Lead)
	}

	// Beside a service, or in a message, an address is no question about it.
	for _, q := range []string{"Is Claude down? I use it on myapp.com", "529 overloaded_error at https://myapp.com/x", "how do I watch myapp.com?"} {
		if f := s.Find(q, nil); strings.Contains(strings.Join(f.Lead, " "), "We don’t watch") {
			t.Errorf("%s: %q", q, f.Lead)
		}
	}
}

func TestAnEarlierServiceDoesNotAnswerAnotherQuestion(t *testing.T) {
	s := sources(t)

	if f := s.Find("What does 529 mean?", []string{"Is Claude down?"}); len(f.Lead) != 0 {
		t.Errorf("the meaning of an error opens with %q", f.Lead)
	}

	if f := s.Find("Is it still down?", []string{"Is Claude down?"}); strings.Join(f.Lead, " ") != claudeNow {
		t.Errorf("the same service again opens with %q", f.Lead)
	}
}
