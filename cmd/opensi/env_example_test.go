package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every name in configs/.env.example is one something reads: a string in the
// program's own code, a name in the catalog, or a setting of the framework.
// A name nothing reads tells an operator that setting it turns something on.
func TestEnvExampleNamesAreRead(t *testing.T) {
	root := filepath.Join("..", "..")

	// Read by GoFr itself, not by a line of ours.
	read := map[string]bool{"APP_NAME": true, "HTTP_PORT": true, "DB_PASSWORD": true, "DB_PORT": true}

	name := regexp.MustCompile(`\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*\b`)
	quoted := regexp.MustCompile(`"[^"\n]*"`)

	for _, dir := range []string{"cmd", "internal", "catalog", "configs"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}

			code := strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
			if !code && !strings.HasSuffix(path, ".yaml") {
				return nil
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			// In Go a name counts inside a string; a comment does not.
			found := []string{string(raw)}
			if code {
				found = quoted.FindAllString(string(raw), -1)
			}

			for _, s := range found {
				for _, n := range name.FindAllString(s, -1) {
					read[n] = true
				}
			}

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, "configs", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]*)=`).FindAllStringSubmatch(string(raw), -1) {
		if !read[m[1]] {
			t.Errorf("configs/.env.example lists %s, which no code and no catalog entry reads", m[1])
		}
	}
}
