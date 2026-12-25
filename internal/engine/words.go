package engine

import (
	"regexp"
	"strings"
)

// Our status words are ours: a provider's page is never said to report
// "degraded service" or "a partial outage" (I108). A sentence quotes the
// page's own title, where there is one, and then says what we show it as.

// moreRE is what we add to a title to say how many more incidents the page
// lists.
var moreRE = regexp.MustCompile(` \(and (\d+) more[^)]*\)$`)

// PageTitle is the official page's own title of the incident it reports, or
// "". The titles some readers make up themselves are not the page's words.
func (v *Service) PageTitle() string {
	if o := v.Def.Official; (o != nil && o.Format == "rhealth") || v.OfficialTitle == "Incident" {
		return ""
	}

	return strings.TrimRight(strings.TrimSpace(moreRE.ReplaceAllString(v.OfficialTitle, "")), ".")
}

// PageReport is what the official page reports while it reports trouble.
func (v *Service) PageReport() string {
	what := "a problem"
	if t := v.PageTitle(); t != "" {
		what = "“" + t + "”"
		if m := moreRE.FindStringSubmatch(v.OfficialTitle); m != nil {
			what += " and " + m[1] + " more"
		}
	}

	return v.Def.OfficialOwner() + "’s status page reports " + what + ". We show it as " + v.Official.Shown() + "."
}

// OfficialDetail is what the API and the MCP server give as the official
// signal's detail: the page's own words, and with no title of its own while
// it reports trouble, no word of ours put in its mouth.
func (v *Service) OfficialDetail() string {
	if v.Official.Bad() && v.PageTitle() == "" {
		return v.PageReport()
	}

	return v.OfficialMsg
}
