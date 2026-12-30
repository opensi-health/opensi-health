package bucket

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"time"
)

// Step is one thing that a check did.
type Step struct {
	Name string
	Took time.Duration
	Err  string // empty: it worked
}

// Result is what a check found.
type Result struct {
	Steps []Step
	Key   string
	// Left: the test file may still be in the bucket.
	Left bool
}

// OK: every step worked.
func (r *Result) OK() bool {
	for _, s := range r.Steps {
		if s.Err != "" {
			return false
		}
	}

	return len(r.Steps) > 0
}

// Check writes a small file with a random name, reads it back and deletes it.
// It never touches another object. A file that may have been written is
// deleted even when the read failed.
func (b *Bucket) Check(ctx context.Context) *Result {
	r := &Result{Key: "opensi-storage-check/" + rand.Text() + ".txt"}
	want := []byte("OpenSI Health storage check " + rand.Text() + "\n")

	step := func(name string, do func() string) bool {
		began := time.Now()
		problem := do()
		r.Steps = append(r.Steps, Step{Name: name, Took: time.Since(began), Err: problem})

		return problem == ""
	}

	var refused *Error

	wrote := step("Write a test file", func() string {
		err := b.Put(ctx, r.Key, want)
		errors.As(err, &refused)

		return words(err)
	})
	if wrote {
		step("Read it back", func() string {
			got, err := b.Get(ctx, r.Key)
			if err == nil && !bytes.Equal(got, want) {
				return "what came back is not what was written"
			}

			return words(err)
		})
	}

	// After a refused write there is nothing to delete. After no answer, or a
	// fault of S3's own, there may be. The visitor may have left: the file goes all the same.
	if wrote || refused == nil || refused.Status >= 500 {
		r.Left = !step("Delete it", func() string { return words(b.Delete(context.WithoutCancel(ctx), r.Key)) })
	}

	return r
}

// known says in words what S3's most usual codes mean here.
var known = map[string]string{
	"AccessDenied":                 "the key has no permission for this",
	"InvalidAccessKeyId":           "S3 does not know " + EnvKeyID,
	"SignatureDoesNotMatch":        EnvSecret + " does not belong to " + EnvKeyID,
	"NoSuchBucket":                 "there is no bucket of that name",
	"PermanentRedirect":            "the bucket is in another region than " + EnvRegion + " says",
	"AuthorizationHeaderMalformed": "the bucket is probably in another region than " + EnvRegion + " says",
	"RequestTimeTooSkewed":         "the clock of this server is wrong",
}

func words(err error) string {
	if err == nil {
		return ""
	}

	var e *Error
	if errors.As(err, &e) && known[e.Code] != "" {
		return known[e.Code] + " (" + e.Error() + ")"
	}

	return err.Error()
}
