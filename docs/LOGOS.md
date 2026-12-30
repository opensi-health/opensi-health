# Logos

The pictures in `web/static/logos` are the logos of the services, apps and
chat tools that OpenSI Health names.

## Whose they are

Each one is a trademark of its owner. OpenSI Health is independent: it is not
affiliated with, endorsed by or sponsored by any of them. A logo is shown only
to say which product a line is about, beside the product's name.

They are **not** covered by the [licence](../LICENSE) of this project, and
nothing here gives you a right to use them. If you run your own copy, whether
you may show them is between you and their owners. `LOGOS_OFF=all` turns every
one of them off.

If a logo is yours and you want it changed or removed, write to
[aryan@opensi.health](mailto:aryan@opensi.health).

The Grok app stands under the symbol of its maker, from the
[logo page of xAI](https://spacexsi.com/brand), which shows no mark of Grok's own
(read on 26 Dec 2026). Its [terms](https://spacexsi.com/legal/brand-guidelines)
let others use it to refer to its services, unaltered.

## Taking one down

Set `LOGOS_OFF` to its name and restart: `LOGOS_OFF=openai,openai-codex`. The
name is the file's, without `.webp`; for a service that is its slug. `chatgpt`,
`claude` and the other names in `logoNames` (`internal/web/logos.go`) work too.
The pages
show two letters again and the picture is no longer served. A name that has no
logo is reported in the log. To take one down for good, delete the file and
add the slug to the list in `internal/web/logos_test.go`.

A company with more than one entry has more than one name: OpenAI is `openai`
and `openai-codex`, Anthropic `anthropic` and `claude-code`, Google
`gemini-api`, `google-cloud`, `notebooklm`, `gmail`, `google-drive`,
`google-meet`, `google-calendar` and `google-docs`, Microsoft `azure`, `azure-openai` and `vscode`, GitHub `github` and
`github-copilot`, AWS `aws` and `bedrock`, Vercel `vercel`,
`vercel-ai-gateway` and `v0`, Cloudflare `cloudflare` and
`cloudflare-ai-gateway`, xAI `xai` and `grok`, Atlassian `jira` and
`confluence`.

GitHub's mark at the top of every page is the way to the source of this
project. It is GitHub's own shape, drawn in the grey of the text round it.
`LOGOS_OFF=github` puts the word in its place.

## Adding or changing one

- Take it from the maker's own site: the symbol, not the name written out, in
  its current form. Read what the maker says about using it first.
- Do not redraw it, recolour it or add to it. The only change is its size.
- Save it as `web/static/logos/<slug>.webp`, 128 by 128 pixels on white and at
  most 6 KB. An app icon fills the square. A bare symbol gets white space
  around it, about 74% of the square, so that all look equally heavy.
- Look at it at 28, 36 and 60 pixels on a light and a dark page. A blurred or
  outdated logo is worse than two letters.

In a template, `{{template "mark" dict "D" $service "Size" ""}}` draws a
service, and `{{template "logo-or" dict "Name" "vscode" "Letters" "VS" "Class"
"" "Size" ""}}` anything else that has a file here.

## The signs in the city

The picture on the home page has ten places for a logo on a wide screen and five
on a narrower one (up to about 1,140 pixels), never more. While all is well they belong to the services in
`signs` in `internal/web/logos.go`, the best known first. A service with a
problem takes the place of the least known one that is fine, and gives it back
when it is over; with more problems than places the worst come first, and the
others have a label. A service with no logo here has only the label. Sponsors
have the last places. The company that hosts the instance (`HOSTED_BY`), if it is
in the catalog, not among the other big services, and has a logo, keeps the
fourth place, so a small screen has it too. Then the last service of the list
has no sign.

The logos of the ten are one picture, `web/static/city-signs.webp`: 640 by 256
pixels, the files of `web/static/logos` side by side in the order of that list,
five in a row. Any other logo comes from its own file when it is needed. Make the
picture again when the list or one of those files
changes. The state of a service shows in the light round its sign, never in the
logo.

With `LOGOS_OFF` naming one of the ten, that tower has no sign, this picture is
no longer served and the page loads the other nine from their own files.
