package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// An image built without a tag (a platform that builds main) is named by the
// newest release of CHANGELOG.md, not "dev": scripts/version.sh prints that
// heading, and the Dockerfile asks it when no VERSION is passed.
func TestUntaggedBuildIsNamedByTheChangelog(t *testing.T) {
	log, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}

	want := strings.TrimPrefix(regexp.MustCompile(`(?m)^## (v\d+\.\d+\.\d+)`).FindString(string(log)), "## ")
	if want == "" {
		t.Fatal("CHANGELOG.md has no release heading")
	}

	out, err := exec.Command("sh", "../../scripts/version.sh").Output()
	if err != nil {
		t.Fatalf("scripts/version.sh: %v", err)
	}

	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("scripts/version.sh = %q, want %q", got, want)
	}

	docker, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(docker), "sh scripts/version.sh") || !strings.Contains(string(docker), "ARG VERSION=\n") {
		t.Fatal("the Dockerfile does not fall back to scripts/version.sh when no VERSION is passed")
	}
}
