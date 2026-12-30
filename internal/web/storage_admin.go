package web

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/bucket"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// /admin/storage: whether the bucket attached to this server works. It is
// there only when a setting of one is (package bucket).

const storagePath = "/admin/storage"

// Storage is the bucket and what checks it.
type Storage struct {
	*bucket.Bucket
	Check func(context.Context) *bucket.Result
}

// storageStep is one line of a result.
type storageStep struct{ Name, Took, Err string }

// adminStorage is GET /admin/storage.
func (w *Web) adminStorage(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	if w.Storage == nil {
		return w.fail(ctx, httpx.NotFound("There is nothing here."))
	}

	return w.private(ctx, "admin_storage", w.storagePage(v))
}

// adminStorageCheck is POST /admin/storage: one check, then its result.
func (w *Web) adminStorageCheck(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	if w.Storage == nil {
		return w.fail(ctx, httpx.NotFound("There is nothing here."))
	}

	if v.CSRF == "" || !httpx.Equal(httpx.From(ctx).Form.Get("csrf"), v.CSRF) {
		return w.fail(ctx, httpx.Forbidden("This form has expired. Go back, refresh and try again."))
	}

	p := w.storagePage(v)
	data, _ := p.D.(map[string]any)

	switch {
	case !w.Storage.Ready():
	case !w.storageBusy.TryLock():
		httpx.From(ctx).SetStatus(http.StatusConflict)

		data["Busy"] = true
	default:
		defer w.storageBusy.Unlock()

		r := w.Storage.Check(ctx)
		steps := make([]storageStep, 0, len(r.Steps))

		for _, s := range r.Steps {
			steps = append(steps, storageStep{s.Name, fmt.Sprintf("%d ms", max(1, s.Took.Milliseconds())), s.Err})

			if s.Err != "" {
				ctx.Logger.Errorf("admin: storage check: %s: %s", s.Name, s.Err)
			}
		}

		data["Steps"], data["OK"], data["At"] = steps, r.OK(), p.Now.UTC().Format("15:04 MST on 2 January")

		if r.Left {
			data["Left"] = r.Key
		}
	}

	return w.private(ctx, "admin_storage", p)
}

func (w *Web) storagePage(v Viewer) *Page {
	p := w.page(titled("Admin: Storage"), "Whether the storage bucket works.", storagePath)
	p.Viewer, p.Nav, p.Section = v, "admin", "admin-storage"
	noStats(p)

	if p.Now.IsZero() {
		p.Now = time.Now()
	}

	p.D = map[string]any{"Bucket": w.Storage.Name, "Region": w.Storage.Region, "Ready": w.Storage.Ready(),
		"Missing": w.Storage.Missing, "Wrong": w.Storage.Wrong}

	return p
}
