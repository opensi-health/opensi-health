package account

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// The guard for addresses a customer gives us lives in internal/netguard.
// These names stay for the packages that reach it through this one.

// ErrBlockedAddress is returned when a URL points inside our own network.
var ErrBlockedAddress = netguard.ErrBlockedAddress

// Resolver is the part of net.Resolver the save-time check uses.
type Resolver = netguard.Resolver

// CheckPublicURL validates a webhook or model address at save time.
func CheckPublicURL(ctx context.Context, raw string, r Resolver) (*url.URL, error) {
	return netguard.CheckPublicURL(ctx, raw, r)
}

// GuardedTransport refuses to connect to a non-public address.
func GuardedTransport() *http.Transport { return netguard.GuardedTransport() }

// GuardedClient is the HTTP client for webhooks a customer gave us.
func GuardedClient(timeout time.Duration) *http.Client { return netguard.GuardedClient(timeout) }
