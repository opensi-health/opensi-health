package account

import (
	"net/url"
	"regexp"
	"strings"
)

// The setup a customer copies for a check they run. It calls their provider
// once with their own key, which is read from their own environment, and
// sends OpenSI only the status code and the time the call took. Nothing in
// it is secret: the key and the report token are named, never written in.

// reportModel is what a reported check's model may contain. The model is
// written into a shell script and a JSON body, so it is held to the
// characters model IDs use.
var reportModel = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,255}$`)

// call is one provider's request, as curl arguments.
type call struct {
	url     string
	headers []string // with $PROVIDER_API_KEY where the key goes
	body    string
}

// callFor builds the smallest request that is still a real call: one
// output token.
func callFor(kind, base, model string) (call, bool) {
	base = strings.TrimRight(base, "/")

	switch kind {
	case "llm.openai":
		cap := "max_tokens"
		if u, err := url.Parse(base); err == nil && u.Host == "api.openai.com" {
			cap = "max_completion_tokens"
		}

		return call{
			url:     base + "/chat/completions",
			headers: []string{`Authorization: Bearer $PROVIDER_API_KEY`},
			body:    `{"model":"` + model + `","` + cap + `":1,"messages":[{"role":"user","content":"Reply with one word."}]}`,
		}, true
	case "llm.anthropic":
		if base == "" {
			base = "https://api.anthropic.com"
		}

		return call{
			url:     base + "/v1/messages",
			headers: []string{`x-api-key: $PROVIDER_API_KEY`, `anthropic-version: 2023-06-01`},
			body:    `{"model":"` + model + `","max_tokens":1,"messages":[{"role":"user","content":"Reply with one word."}]}`,
		}, true
	case "llm.gemini":
		if base == "" {
			base = "https://generativelanguage.googleapis.com/v1beta"
		}

		return call{
			url:     base + "/models/" + model + ":generateContent",
			headers: []string{`x-goog-api-key: $PROVIDER_API_KEY`},
			body:    `{"contents":[{"parts":[{"text":"Reply with one word."}]}],"generationConfig":{"maxOutputTokens":1}}`,
		}, true
	}

	return call{}, false
}

// reportScript is the shell script: POSIX sh, curl and awk.
func reportScript(endpoint string, c call) string {
	var b strings.Builder

	b.WriteString("# Calls your provider once with your own key, then sends OpenSI Health only\n")
	b.WriteString("# the status code and how long the call took. The key and the answer stay here.\n")
	b.WriteString("# Needs PROVIDER_API_KEY and OPENSI_REPORT_TOKEN in the environment.\n")
	b.WriteString("out=$(curl -s -o /dev/null -m 60 -w '%{http_code} %{time_total}' \\\n")
	b.WriteString("  -X POST " + shellQuote(c.url) + " \\\n")

	for _, h := range c.headers {
		b.WriteString("  -H \"" + h + "\" \\\n")
	}

	b.WriteString("  -H 'Content-Type: application/json' \\\n")
	b.WriteString("  -d " + shellQuote(c.body) + ")\n")
	b.WriteString("rc=$?\n")
	b.WriteString("code=${out%% *}\n")
	b.WriteString("ms=$(awk -v t=\"${out##* }\" 'BEGIN { printf \"%d\", t * 1000 }')\n")
	b.WriteString("err=\"\"\n")
	b.WriteString("if [ \"$code\" = \"000\" ]; then\n")
	b.WriteString("  code=0\n")
	b.WriteString("  if [ \"$rc\" -eq 28 ]; then err=timeout; else err=network; fi\n")
	b.WriteString("fi\n")
	b.WriteString("curl -s -m 10 -X POST " + shellQuote(endpoint) + " \\\n")
	b.WriteString("  -H \"Authorization: Bearer $OPENSI_REPORT_TOKEN\" \\\n")
	b.WriteString("  -H 'Content-Type: application/json' \\\n")
	b.WriteString("  -d \"{\\\"status\\\":$code,\\\"latency_ms\\\":$ms,\\\"error\\\":\\\"$err\\\"}\"\n")

	return b.String()
}

// reportAction is the GitHub Actions workflow around the same script.
func reportAction(name, script string) string {
	var b strings.Builder

	b.WriteString("# .github/workflows/opensi-check.yml\n")
	b.WriteString("# Add two repository secrets: PROVIDER_API_KEY (your own key; a separate key\n")
	b.WriteString("# with a low spending limit is best) and OPENSI_REPORT_TOKEN.\n")
	b.WriteString("name: OpenSI Health check\n")
	b.WriteString("on:\n")
	b.WriteString("  schedule:\n")
	b.WriteString("    # Every 10 minutes. GitHub may start a scheduled run late, and on a private\n")
	b.WriteString("    # repository each run counts as a minute of your Actions time.\n")
	b.WriteString("    - cron: \"*/10 * * * *\"\n")
	b.WriteString("  workflow_dispatch:\n")
	b.WriteString("jobs:\n")
	b.WriteString("  check:\n")
	b.WriteString("    runs-on: ubuntu-latest\n")
	b.WriteString("    timeout-minutes: 3\n")
	b.WriteString("    steps:\n")
	b.WriteString("      - name: " + yamlName(name) + "\n")
	b.WriteString("        env:\n")
	b.WriteString("          PROVIDER_API_KEY: ${{ secrets.PROVIDER_API_KEY }}\n")
	b.WriteString("          OPENSI_REPORT_TOKEN: ${{ secrets.OPENSI_REPORT_TOKEN }}\n")
	b.WriteString("        run: |\n")

	for _, line := range strings.Split(strings.TrimRight(script, "\n"), "\n") {
		b.WriteString("          " + line + "\n")
	}

	return b.String()
}

// reportCron is the line for a crontab, around a saved copy of the script.
const reportCron = "# Save the script as opensi-check.sh, set the two variables in it or in the\n" +
	"# crontab, and run it every minute:\n" +
	"* * * * * PROVIDER_API_KEY=... OPENSI_REPORT_TOKEN=... sh /path/to/opensi-check.sh >/dev/null 2>&1\n"

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// yamlName keeps a step name on one line and free of YAML syntax.
func yamlName(name string) string {
	return "Check " + strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`:#'"{}[]&*!|>%@`+"`", r) {
			return ' '
		}

		return r
	}, name) + " and report to OpenSI Health"
}

// setup is what the dashboard shows for one reported check.
type setup struct {
	Script string
	Action string
	Cron   string
}

func setupFor(baseURL, name, kind, base, model string) (setup, bool) {
	c, ok := callFor(kind, base, model)
	if !ok || !reportModel.MatchString(model) {
		return setup{}, false
	}

	script := reportScript(strings.TrimRight(baseURL, "/")+ReportPath, c)

	return setup{Script: script, Action: reportAction(name, script), Cron: reportCron}, true
}
