package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/bucket"
)

func storageSite(t *testing.T, set map[string]string, r *bucket.Result) (*Web, *int) {
	t.Helper()

	w, _ := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	checks := 0
	w.Storage = &Storage{Bucket: bucket.New(func(k string) string { return set[k] }),
		Check: func(context.Context) *bucket.Result { checks++; return r }}

	return w, &checks
}

func storageSet() map[string]string {
	return map[string]string{bucket.EnvName: "a-bucket", bucket.EnvRegion: "us-east-1", bucket.EnvKeyID: "KEYID", bucket.EnvSecret: "hush"}
}

var pressed = in{form: map[string]string{"csrf": "tok"}}

func TestStorageCheck(t *testing.T) {
	t.Parallel()

	good := &bucket.Result{Key: "k.txt", Steps: []bucket.Step{{Name: "Write a test file", Took: 42 * time.Millisecond}}}
	w, checks := storageSite(t, storageSet(), good)

	r := do(t, w.adminStorage, in{})
	mustHave(t, "before", r.body, "a-bucket", "us-east-1", "Check the bucket", `name="csrf" value="tok"`)
	mustLack(t, "before", r.body, "KEYID", "hush", `id="result"`)

	if *checks != 0 {
		t.Error("opening the page made a check")
	}

	r = do(t, w.adminStorageCheck, pressed)
	mustHave(t, "after", r.body, "The bucket works", "Write a test file", "42 ms", "Worked", "Check again")
	mustLack(t, "after", r.body, "KEYID", "hush", "may still be")

	if r = do(t, w.adminStorageCheck, in{form: map[string]string{"csrf": "x"}}); r.code != http.StatusForbidden || *checks != 1 {
		t.Errorf("without the token: %d, %d checks", r.code, *checks)
	}

	w.storageBusy.Lock()

	if r = do(t, w.adminStorageCheck, pressed); r.ex.Status() != http.StatusConflict || !strings.Contains(r.body, "running already") || *checks != 1 {
		t.Errorf("beside another check: %d, %d checks", r.code, *checks)
	}
}

func TestStorageCheckThatFails(t *testing.T) {
	t.Parallel()

	w, _ := storageSite(t, storageSet(), &bucket.Result{Key: "k.txt", Left: true, Steps: []bucket.Step{{Name: "Delete it", Err: "no <permission>"}}})
	r := do(t, w.adminStorageCheck, pressed)
	mustHave(t, "failed", r.body, "The bucket doesn’t work", "no &lt;permission&gt;", "Failed", "may still be in the bucket: k.txt")
}

func TestStorageWithASettingMissing(t *testing.T) {
	t.Parallel()

	set := storageSet()
	delete(set, bucket.EnvSecret)

	w, checks := storageSite(t, set, nil)
	for _, r := range []out{do(t, w.adminStorage, in{}), do(t, w.adminStorageCheck, pressed)} {
		mustHave(t, "missing", r.body, "Not set: S3_SECRET_ACCESS_KEY")
		mustLack(t, "missing", r.body, "Check the bucket")
	}

	if *checks != 0 {
		t.Error("checked without a key")
	}
}

func TestStorageIsForOperators(t *testing.T) {
	t.Parallel()

	w, checks := storageSite(t, storageSet(), nil)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, CSRF: "tok"} }

	if a, b := do(t, w.adminStorage, in{}), do(t, w.adminStorageCheck, pressed); a.code != http.StatusNotFound || b.code != http.StatusNotFound || *checks != 0 {
		t.Errorf("a customer gets %d and %d", a.code, b.code)
	}

	none, _ := site(t)
	none.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	if r := do(t, none.adminStorage, in{}); r.code != http.StatusNotFound {
		t.Errorf("without a bucket: %d", r.code)
	}
}
