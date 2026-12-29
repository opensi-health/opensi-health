package account

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestHumanSignedOneTimePayment(t *testing.T) {
	if SafeNext("/human") != "/human" || SafeNext("/human//other") != "" || SafeNext("/human?next=https://example.org") != "" {
		t.Fatal("unexpected return path")
	}
	r := newBillingRig(t)
	r.b = NewBilling(r.repo, dodoConfig(DodoTest), "https://health.example", r.clk.now, nil)
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	previous := 0
	r.b.single = func(_ context.Context, _ []byte) (bool, error) { previous++; return true, nil }
	h := r.b.HumanPayments(store.New(db), "pdt_pass")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/checkouts/preview":
			fmt.Fprint(w, `{"total_price":9900,"currency":"INR","recurring_breakup":null}`)
		case "/checkouts":
			fmt.Fprint(w, `{"session_id":"cs_1","checkout_url":"https://checkout.example/session"}`)
		case "/payments/pay_1":
			fmt.Fprint(w, `{"payment_id":"pay_1","checkout_session_id":"cs_1","status":"succeeded","total_amount":9900,"currency":"INR","product_cart":[{"product_id":"pdt_pass"}]}`)
		default:
			t.Errorf("unexpected path %q", req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	r.b.dodoAPI = srv.URL
	now := r.clk.now()
	m.ExpectBegin()
	m.ExpectQuery("SELECT id FROM users").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	m.ExpectQuery("SELECT COUNT").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
	m.ExpectExec("INSERT INTO human_passes").WithArgs("cs_1", 7, true, "pdt_pass", store.T(now)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectCommit()
	if to, err := h.Checkout(t.Context(), &Session{UserID: 7, Email: "person@example.org"}); err != nil || to != "https://checkout.example/session" {
		t.Fatal(to, err)
	}

	data := map[string]any{"payment_id": "pay_1", "checkout_session_id": "cs_1", "status": "succeeded", "total_amount": 9900, "currency": "INR", "product_cart": []map[string]string{{"product_id": "pdt_pass"}}}
	event := map[string]any{"type": "payment.succeeded", "data": data}
	product := func() {
		m.ExpectQuery("SELECT product").WithArgs("cs_1", true).WillReturnRows(sqlmock.NewRows([]string{"product"}).AddRow("pdt_pass"))
	}
	product()
	data["currency"] = "USD"
	if err := r.dodo(t, "msg_wrong", event); err == nil {
		t.Fatal("accepted wrong currency")
	}
	data["currency"] = "INR"
	product()
	m.ExpectExec("UPDATE human_passes SET payment_id").WithArgs("pay_1", store.T(now.Add(14*24*time.Hour)), "cs_1").WillReturnResult(sqlmock.NewResult(0, 1))
	for range 2 {
		if err := r.dodo(t, "msg_pass", event); err != nil {
			t.Fatal(err)
		}
	}
	m.ExpectExec("UPDATE human_passes SET revoked").WithArgs("pay_1", true).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := r.dodo(t, "msg_refund", map[string]any{"type": "refund.succeeded", "data": map[string]string{"payment_id": "pay_1"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.dodo(t, "msg_other", map[string]any{"type": "payment.failed"}); err != nil || previous != 1 {
		t.Fatal("existing event handler lost", err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if r.repo.plan(r.team) != "free" {
		t.Fatal("personal pass changed team plan")
	}
}
