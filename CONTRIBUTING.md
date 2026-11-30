# Contributing to Clash

Thanks for helping. Clash is a prototype, and the most valuable contributions are:

- **False alarms or misses on real repos.** Open an issue with the two branches (or a minimal repro) and the report output.
- **Parser edge cases** in `ts.go` (TypeScript syntax the lightweight parser gets wrong).
- **New adapters:** Python, Java, Jest/Vitest test output, Postgres/MySQL replay in containers.

## Development

```bash
go vet ./...
go test -count=1 ./...          # needs Go 1.22+, git, and Node 22+
go test -short ./...            # skips the two end-to-end demo tests
```

Every new check should come with a test, and ideally a pair of branches in
`cmd/mkdemo` that shows it.

By contributing you agree your work is released under the MIT License.
