package web

import (
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Logos are the makers' own, one picture per name in web/static/logos: the
// slug of a service, or the name of an app or a place an alert can go to
// (vscode, slack). They belong to their owners and only say which product a
// line is about; docs/LOGOS.md has the rules. A name with no picture shows
// its letters.
const (
	logoDir = "logos/"
	logoExt = ".webp"
	// EnvLogosOff lists the names whose logo is not shown, with commas between
	// them, or "all". It is how one is taken down without a new build.
	EnvLogosOff = "LOGOS_OFF"
)

// logoNames are the products that go by the logo of a service under another
// name, so that a page can ask for "ChatGPT" and get the one there is.
var logoNames = map[string]string{
	"chatgpt": "openai", "claude": "anthropic", "codex": "openai-codex", "copilot-cli": "github-copilot",
	"gemini": "gemini-api", "gemini-cli": "gemini-api", "perplexity": "perplexity-api", "vs code": "vscode",
}

// logoName is the name of the file that a product's logo is in.
func logoName(name string) string {
	name = strings.ToLower(name)
	if n, ok := logoNames[name]; ok {
		return n
	}

	return name
}

// readLogos finds the logos this instance shows.
func (w *Web) readLogos() error {
	files, err := fs.Glob(w.static, logoDir+"*"+logoExt)
	if err != nil {
		return err
	}

	off := strings.Split(w.LogosOff, ",")
	for i, name := range off {
		off[i] = logoName(strings.TrimSpace(name))
	}

	all := slices.Contains(off, "all")
	w.logos = make(map[string]bool, len(files))

	for _, f := range files {
		name := strings.TrimSuffix(path.Base(f), logoExt)
		w.logos[name] = !all && !slices.Contains(off, name)
	}

	for _, name := range off {
		if _, ok := w.logos[name]; !ok && name != "all" && name != "" {
			w.Logf("%s names %q, which has no logo", EnvLogosOff, name)
		}
	}

	return nil
}

// logo is the address of a name's logo, or "" for one that shows letters.
func (w *Web) logo(name string) string {
	name = logoName(name)
	if !w.logos[name] {
		return ""
	}

	return w.assetURL(logoDir + name + logoExt)
}

// hiddenLogo reports whether a file is a logo that is switched off. It is not
// served then either, so that a page kept somewhere else cannot show it.
func (w *Web) hiddenLogo(file string) bool {
	name, ok := strings.CutPrefix(file, logoDir)

	return ok && !w.logos[strings.TrimSuffix(name, logoExt)]
}
