package notify

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A guest is stopped by two answers in a row that its address is gone, or by
// five failures in a row that are a day apart from first to last; neither a
// burst of failures nor one "gone" after another failure is enough.
func TestI146WhatStopsAGuest(t *testing.T) {
	ctx := context.Background()

	for name, tc := range map[string]struct {
		answers []int
		apart   time.Duration
		stopped bool
	}{
		"a failure, then gone":      {[]int{500, 404}, time.Hour, false},
		"gone, a failure, gone":     {[]int{404, 500, 410}, time.Hour, false},
		"gone twice":                {[]int{500, 404, 410}, time.Hour, true},
		"five in an hour":           {[]int{500, 500, 500, 500, 500, 500, 500}, time.Minute, false},
		"five over less than a day": {[]int{500, 500, 500, 500, 500}, 5 * time.Hour, false},
		"five over a day":           {[]int{500, 500, 500, 500, 500}, 6 * time.Hour, true},
		"four over days":            {[]int{500, 500, 500, 500}, 48 * time.Hour, false},
		"one arrived between":       {[]int{500, 500, 500, 200, 500, 500, 500, 500}, 7 * time.Hour, false},
	} {
		r := newGuestRig(t)
		now := t0
		r.d.o.Now = func() time.Time { return now }
		token := r.connect(t, account.GuestInput{URL: guestSlackURL})

		for i, code := range tc.answers {
			now = now.Add(tc.apart)
			r.out.answer = code
			ev := event(incident.Opened, status.Major)
			ev.Incident.ID = uint64(i + 1)
			r.d.HandleIncident(ctx, ev)
		}

		if v, _ := r.g.Guest(ctx, token); v.Stopped != tc.stopped {
			t.Errorf("%s: stopped %v", name, v.Stopped)
		}
	}
}

// The message with the code is sent before there is a secret, so it carries
// no signature; the message that follows the set-up does.
func TestI142TheCodeIsNotSigned(t *testing.T) {
	r := newGuestRig(t)

	var signed []string

	r.d.o.HTTP.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		signed = append(signed, req.Header.Get("X-OpenSI-Signature")+req.Header.Get("X-OpenSI-Timestamp"))

		return r.out.RoundTrip(req)
	})

	if err := r.g.SendCode(context.Background(), ownURL, "123456"); err != nil {
		t.Fatal(err)
	}

	r.connect(t, account.GuestInput{URL: ownURL, Secret: "signing"})

	if len(signed) != 2 || signed[0] != "" || !strings.HasPrefix(signed[1], "sha256=") {
		t.Errorf("signatures %q", signed)
	}
}
