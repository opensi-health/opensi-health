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

You can also ask for a service on the site: <https://opensi.health/tools>.

## Report a wrong status

Open an issue with the provider, the time (UTC), what the site showed, and
what the provider's own page showed. A screenshot of both helps.

## Fix a defect

1. Write a test that fails because of the defect.
2. Make the test pass.
3. Run the checks below.

```sh
gofmt -l internal cmd smoke migrations itest   # prints nothing
go vet ./...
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

By contributing you agree that your contribution is licensed under the
[MIT licence](LICENSE).
