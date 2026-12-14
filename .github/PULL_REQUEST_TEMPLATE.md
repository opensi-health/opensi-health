**What this changes, in one or two sentences:**

**How you checked it:**

- [ ] `gofmt -l .` prints nothing
- [ ] `go vet ./...` and `staticcheck ./...` are clean
- [ ] `go test ./... -count=1` passes
- [ ] A test fails without this change (for a fix)
- [ ] No key, token or password is in the change
