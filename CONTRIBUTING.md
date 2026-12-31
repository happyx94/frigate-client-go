# Contributing

Bug reports and PRs are welcome. Small PRs on one topic are easiest to review.

- Bugs: use the bug report form. It asks for the versions we need and a small example.
- New API or a behavior change: open an issue first so we can agree on the shape.
- Add a test for what you change, and a line under `Unreleased` in `CHANGELOG.md`.

## Running the checks

Go 1.22 is the oldest supported version. These are the checks CI runs:

```sh
gofmt -l .
go vet ./...
go test -race -count=1 ./...
go test -run='^$' -fuzz=FuzzDecode -fuzztime=30s .
```

The live tests (`TestLive*`) need a running Frigate server. The `integration` job in `.github/workflows/ci.yml` shows how CI starts one.

## Security

Please report security problems privately, as described in [SECURITY.md](SECURITY.md).
