package migrations

import (
	"strings"
	"testing"
)

func TestTheChatStoresNoWords(t *testing.T) {
	if _, ok := All()[chatKey]; !ok {
		t.Fatalf("migration %d has to be there", chatKey)
	}

	for _, table := range chatTables {
		for _, never := range []string{"TEXT", "question", "answer ", "BLOB", " ip", "team"} {
			if strings.Contains(table, never) {
				t.Errorf("a table of the chat has %q in it:\n%s", never, table)
			}
		}
	}

	if !strings.Contains(chatTables[2], "ON DELETE CASCADE") {
		t.Error("the count of an account's questions has to go with the account")
	}
}
