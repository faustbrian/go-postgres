# Repository standards

[Documentation index](README.md) · [Repository entry](../README.md)

- `scripts/check.sh` is the maintained entry point; CI runs the same script.
- Production Go source satisfies GO-SAFETY-1: no `unsafe`, cgo, or
  `go:linkname`.
- Behavioral changes use red-green-refactor; database semantic claims use
  integration tests.
- Fuzz regressions remain checked into `testdata/fuzz`.
- Documentation, changelog, compatibility, and security contracts change with
  public behavior.
- Commits are Conventional Commits with an explanatory body.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
