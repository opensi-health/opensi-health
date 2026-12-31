# Contributing

Thank you for helping. The three most useful contributions are small.

## Add a service

A service is a YAML entry in `catalog/`. No Go code is needed for a service
whose status page is one of the kinds we already read. See
[Adding a service](README.md#adding-a-service-yaml-only) in the README.

Open a pull request with:

- the YAML entry
- the URL of the provider's official status page
- one line that says how you checked the entry (`opensi` run locally, or the
  test suite)

A new service shows two letters until it has a logo. Add its slug to the list in
`internal/web/logos_test.go`, or its logo as [`docs/LOGOS.md`](docs/LOGOS.md)
says.

To suggest a company without writing an entry, add a line to
`data/finder/names.csv`; the weekly finder looks for its status page. A company
that is in `data/finder/declined.csv` is not looked up.

You can also ask for a service on the site: <https://opensi.health/tools>.

You can also ask for one with the **Provider request** issue form. Issues
labelled [good first issue](https://github.com/opensi-health/opensi-health/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22)
are a good start.

## Report a wrong status

Open a **Data correction** issue with the provider, the time (UTC), what the
site showed, and what the provider's own page showed. A screenshot of both
helps.

## Issues and the board

Issues carry a kind (`bug`, `enhancement`, `data-quality`, `tech-debt`,
`ci`), a priority (`P0` wrong data shown now, `P1` next release, `P2` when
there is time) and, where it applies, `provider:<slug>`. The project board
moves them through Triage, Next, In progress and Done.

## Fix a defect

1. Write a test that fails because of the defect.
2. Make the test pass.
3. Run the checks below.

```sh
gofmt -l .   # prints nothing
make lint    # go vet and staticcheck
go test ./... -count=1
```

The suites that need MySQL and a browser are described under
[Local setup](README.md#local-setup).

## Rules

- No key, token or password in a commit, an issue or a pull request.
- A contribution never changes a status, a ranking or a report for a
  provider. Statuses come only from measurements and official pages.
- Wording on the site: "Super Intelligence" in visible text, and no date
  given as a promise.

## Licence

The project is open source under the
[GNU Affero General Public License, version 3 only](LICENSE)
(AGPL-3.0-only). By submitting a
contribution you agree that it may be distributed under the project's
licence and under commercial licences offered by the maintainer.
