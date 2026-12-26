package smoke

import (
	"fmt"
	"testing"
)

// A short list of one's own services has no search above it.
func TestShortServiceListHasNoSearch(t *testing.T) {
	p := open(t)
	addr := email("short-list")
	p.signIn(addr)
	p.goTo("/app/services#add-service")

	if !p.has("#add-service") {
		t.Skip("own services are off on this server")
	}

	// The row is written directly: the form looks the name up, and this suite
	// needs no name server. A .invalid name is never a real host.
	smokeSQL(t, fmt.Sprintf(`INSERT INTO private_targets (team_id,name,kind,base_url,credentials_enc,every_s,created_at)
		SELECT m.team_id,'Short list','http','https://short-list.invalid/','',300,UTC_TIMESTAMP()
		FROM team_members m JOIN users u ON u.id=m.user_id WHERE u.email='%s' LIMIT 1`, addr))
	p.goTo("/app/services")

	if !p.has("#services tbody tr") {
		t.Fatal("/app/services: the service is not listed, so there is no short list to look at")
	}

	if p.has("#services-find") {
		failf(t, "/app/services: one service, and a search above it")
	}

	// A long address breaks before a dot, after a slash or at a hyphen, and
	// in no word.
	smokeSQL(t, fmt.Sprintf(`INSERT INTO private_targets (team_id,name,kind,base_url,credentials_enc,every_s,created_at)
		SELECT m.team_id,'Long address','http','https://status-page-checker.internal-tools.example.com/health/readiness/api/v2','',300,UTC_TIMESTAMP()
		FROM team_members m JOIN users u ON u.id=m.user_id WHERE u.email='%s' LIMIT 1`, addr))
	resize(p, 768)
	p.goTo("/app/services")

	if cut := p.str(`(function () {
		var el = [...document.querySelectorAll('#services .mono.brk')].find(e => e.textContent.includes('status-page'));
		var nodes = document.createTreeWalker(el, NodeFilter.SHOW_TEXT), all = '', top = null, cut = [], r = document.createRange();
		for (var n; (n = nodes.nextNode());) for (var i = 0; i < n.length; i++) {
			r.setStart(n, i); r.setEnd(n, i + 1);
			var c = n.data[i], y = r.getBoundingClientRect().top;
			if (top !== null && y > top + 4 && c !== '.' && !/[\/-]$/.test(all)) cut.push(all.slice(-8) + '|' + c);
			top = y; all += c;
		}
		return cut.join(', ');
	})()`); cut != "" {
		failf(t, "/app/services at 768px: the address breaks in a word: %s", cut)
	}
}
