package main

import (
	"github.com/opensi-health/opensi-health/internal/bucket"
	"github.com/opensi-health/opensi-health/internal/web"
)

// storageOf is the attached storage bucket, for its check at /admin/storage;
// nil when no bucket is attached.
func storageOf(get func(string) string) *web.Storage {
	b := bucket.New(get)
	if b == nil {
		return nil
	}

	return &web.Storage{Bucket: b, Check: b.Check}
}
