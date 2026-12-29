package migrations

// freeProPlacesKey keeps how many can have Pro for free at a time, once an
// operator sets it on /admin/free-pro.
const freeProPlacesKey = 20261228091001

// free_pro_places has one row, or none while FREE_PRO_LIMIT says the number.
var freeProPlaces = []string{
	`CREATE TABLE IF NOT EXISTS free_pro_places (
		id         TINYINT UNSIGNED  NOT NULL,
		places     SMALLINT UNSIGNED NOT NULL,
		changed_at DATETIME(3)       NOT NULL,
		PRIMARY KEY (id)
	)` + tableOpts,
}
