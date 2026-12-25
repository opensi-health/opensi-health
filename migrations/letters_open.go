package migrations

// lettersOpenKey marks as waiting for a person the reports about billing, an
// account or security that were open, with an address, before reports said
// whether they wait. None of them is mailed now: mailed_at says so.
//
// It can run again: a row it changed is no longer one it picks. The key must
// be higher than every key that has run: a lower one is skipped.
const lettersOpenKey = 20261228044001

var lettersOpen = []string{
	`UPDATE issue_reports SET direct = 1, mailed_at = created_at
	 WHERE direct = 0 AND closed_at IS NULL AND email <> '' AND about IN ('billing', 'security')`,
}
