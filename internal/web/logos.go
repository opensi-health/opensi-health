package web

import (
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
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
	"chatgpt": "openai", "claude": "anthropic", "claude code": "claude-code", "codex": "openai-codex", "copilot-cli": "github-copilot",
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

// signs are the services with a sign on their tower in the city of the home
// page while all is well, the best known first: a small screen shows the first
// five. One with a problem takes the place of a healthy one (cityNeeds), and
// sponsors have the last places (static/city.js, settle). Their logos are in
// one picture, signsFile, in this order, five in a row (docs/LOGOS.md).
var signs = []string{
	"anthropic", "openai", "gemini-api", "cursor", "huggingface",
	"github-copilot", "perplexity-api", "openrouter", "mistral", "deepseek",
}

const signsFile = "city-signs.webp"

// hostOf is the listed service of the company that hosts this instance
// (HOSTED_BY), or nil. Its tower keeps its place in the city whatever happens,
// and the city says why it is there. A service outside AI has no building.
func (w *Web) hostOf() *catalog.Service {
	s := w.Config.Get().Catalog.Resolve(strings.ToLower(strings.TrimSpace(w.HostedBy)))
	if s == nil || s.Category == catalog.CatOther || !w.logos[s.Slug] {
		return nil
	}

	return s
}

// signOf is what the city knows of a service's logo (cityLight).
func (w *Web) signOf(slug string) int {
	if !w.logos[slug] {
		return 0
	}

	return slices.Index(signs, slug) + 2
}

// signsShown reports whether every logo of the picture of signs is shown. With
// one of them switched off the picture is not used or served, and the city
// loads the others one by one.
func (w *Web) signsShown() bool {
	return !slices.ContainsFunc(signs, func(slug string) bool { return !w.logos[slug] })
}

// signsURL is the address of the picture of signs, or "" while it is not shown.
func (w *Web) signsURL() string {
	if !w.signsShown() {
		return ""
	}

	return w.assetURL(signsFile)
}

// hiddenLogo reports whether a file is a logo that is switched off. It is not
// served then either, so that a page kept somewhere else cannot show it.
func (w *Web) hiddenLogo(file string) bool {
	if file == signsFile {
		return !w.signsShown()
	}

	name, ok := strings.CutPrefix(file, logoDir)

	return ok && !w.logos[strings.TrimSuffix(name, logoExt)]
}
