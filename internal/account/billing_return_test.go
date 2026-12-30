package account

import (
	"net/url"
	"strings"
	"testing"
)

// Billing opens under its plain address, whatever the way back to it carried.
func TestBillingReturn(t *testing.T) {
	for _, c := range []struct{ path, query, want string }{
		{BillingPath, "msg=billing_ok&subscription_id=sub_1&payment_id=pay_1&status=active&email=a%40example.com", BillingPath + "?msg=billing_ok"},
		{BillingPath, "subscription_id=sub_1", BillingPath},
		{BillingPath, "period=year&offer=friends&msg=&status=active", BillingPath + "?offer=friends&period=year"},
		{BillingPath, "msg=billing_ok", ""},
		{BillingPath, "period=year", ""},
		{BillingPath, "guide=open", ""},
		{BillingPath, "status=", ""},
		{BillingPath, "", ""},
		{"/app/alerts", "status=active&msg=added", ""},
	} {
		q, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}

		got := billingReturn(c.path, q)
		if got != c.want {
			t.Errorf("%s?%s goes to %q, want %q", c.path, c.query, got, c.want)
		}

		if _, rest, _ := strings.Cut(got, "?"); got != "" {
			if q, err = url.ParseQuery(rest); err != nil || billingReturn(BillingPath, q) != "" {
				t.Errorf("%q is redirected again", got)
			}
		}
	}
}
