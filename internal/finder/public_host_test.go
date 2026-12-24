package finder

import "testing"

func TestPublicHostIsACompanysName(t *testing.T) {
	for host, want := range map[string]bool{
		"status.example.com": true, "status.example.com.": true, "example.ai": true, "status.xn--e1afmkfd.xn--p1ai": true,
		"localhost": false, "localhost.": false, "app.localhost": false, "printer.local": false, "db.internal": false,
		"127.0.0.1": false, "127.1": false, "0x7f.0.0.1": false, "2130706433.": false, "10.0x1": false,
		"": false, ".": false, "example.com:8080": false, "user@example.com": false,
	} {
		if got := publicHost(host); got != want {
			t.Errorf("%q: %t, want %t", host, got, want)
		}
	}
}
