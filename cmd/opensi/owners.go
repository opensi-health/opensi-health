package main

import (
	"context"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/proof"
)

// proofTimeout bounds one read of an owner's file.
const proofTimeout = 5 * time.Second

// wireOwners sets up "Is this your service?". It knows the catalog and the
// tables of the claims, and nothing of the engine: a claim has no way to
// reach a status.
func (a *accounts) wireOwners(app *gofr.App, holder *config.Holder) {
	a.owners = account.NewOwners(a.h, account.OwnersDeps{
		Repo: a.st,
		Service: func(slug string) (account.OwnedService, bool) {
			return ownedService(holder.Get().Catalog.Resolve(slug))
		},
		ByID: ownedByID(holder),
		Look: proof.New(account.GuardedClient(proofTimeout), nil).Look,
	})
	a.owners.Register(app)
}

func ownedByID(holder *config.Holder) func(id uint32) (account.OwnedService, bool) {
	return func(id uint32) (account.OwnedService, bool) {
		return ownedService(holder.Get().Catalog.ServiceByID(id))
	}
}

func ownedService(def *catalog.Service) (account.OwnedService, bool) {
	if def == nil {
		return account.OwnedService{}, false
	}

	return account.OwnedService{ID: def.ID, Slug: def.Slug, Name: def.Name, Domain: def.OwnerDomain(), Page: def.OfficialPage()}, true
}

// owned is what a public page says about the owner of a service.
func (a *accounts) owned(id uint32) (domain string, confirmed time.Time) {
	if a.owners == nil {
		return "", time.Time{}
	}

	if d, at, ok := a.owners.Confirmed(id); ok {
		return d, at
	}

	if def := a.holder.Get().Catalog.ServiceByID(id); def != nil {
		domain = def.OwnerDomain()
	}

	return domain, time.Time{}
}

// loadOwners reads the claims into memory: at start, and every hour in case
// a read failed.
func (a *accounts) loadOwners(ctx *gofr.Context) {
	if a.owners == nil {
		return
	}

	if err := a.owners.Load(ctx); err != nil {
		ctx.Logger.Errorf("load the owners' claims: %v", err)
	}
}

// mailOwners is the owners' part of the minute job that sends on its own.
func (a *accounts) mailOwners(ctx context.Context, stop <-chan struct{}) {
	if a.owners == nil {
		return
	}

	if n, err := a.owners.Send(ctx, stop); err != nil {
		a.log.Errorf("emails to owners: %v", err)
	} else if n > 0 {
		a.log.Infof("owners: %d emails sent", n)
	}
}
