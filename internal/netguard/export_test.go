package netguard

import (
	"context"
	"net/netip"
)

// DialForTest makes the default client's last dial step.
func DialForTest(ctx context.Context, to string) error {
	conn, err := NewClient(Options{}).o.Connect(ctx, netip.MustParseAddrPort(to))
	if err == nil {
		_ = conn.Close()
	}

	return err
}
