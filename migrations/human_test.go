package migrations

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func init() { tested[humanKey] = true }

func TestHumanMigration(t *testing.T) {
	ddl := strings.Join(humanTables, " ")
	if _, ok := All()[humanKey]; !ok || humanKey <= freeProWordsKey || strings.Count(ddl, "ON DELETE CASCADE") != 3 || !strings.Contains(ddl, "PRIMARY KEY(user_id,opening)") || !strings.Contains(ddl, "UNIQUE KEY daily(user_id,bucket,ordinal)") {
		t.Fatal("missing appointment constraints")
	}
}

// GoFr runs a number once and skips one that is lower than the last it ran, so
// two migrations with one number, or one that All leaves out, are never run and
// nothing says so.
func TestEveryNumberIsUsedOnce(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	number := regexp.MustCompile(`(?m)^(?:const |\t+)(?:\w+Key\s*=\s*)?(20\d{12})\b`)
	all, seen := All(), map[string]string{}

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		for _, m := range number.FindAllStringSubmatch(string(src), -1) {
			if first := seen[m[1]]; first != "" {
				t.Errorf("%s is the number of a migration in %s and of one in %s", m[1], first, file)
			}

			seen[m[1]] = file
		}
	}

	if len(seen) != len(all) {
		t.Errorf("the files name %d numbers and All has %d", len(seen), len(all))
	}
}
