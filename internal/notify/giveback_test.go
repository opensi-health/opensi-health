package notify

import (
	"context"
	"testing"
)

// A sign-in email that was not sent is handed back to the day.
func TestASignInEmailCanBeHandedBack(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	for i := range ProviderDay + 1 {
		giveBack, ok := r.d.TakeSignInMail(ctx)
		if !ok {
			t.Fatalf("no room after %d emails that were all handed back", i)
		}

		giveBack()
	}
}
