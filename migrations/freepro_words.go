package migrations

// freeProWordsKey keeps what an operator wrote for the reader of the email
// about a free Pro: an email that did not go out is sent later as it was.
const freeProWordsKey = 20261228070001

var freeProWords = []string{
	`ALTER TABLE free_pro ADD COLUMN words VARCHAR(600) NOT NULL DEFAULT '' AFTER note`,
}
