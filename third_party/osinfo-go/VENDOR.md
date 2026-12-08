# Vendored osinfo-go

This directory is a vendored copy of <https://github.com/tuna2134/osinfo-go>
(commit `cb5d086`, MIT licensed — see `LICENSE`).

It is vendored because the upstream `go.mod` declares the module path as
`osinfo-go` instead of `github.com/tuna2134/osinfo-go`, which makes
`go get github.com/tuna2134/osinfo-go` fail with "module declares its path as".
The only changes made here are:

- `go.mod`: `module osinfo-go` → `module github.com/tuna2134/osinfo-go`
- `domain/*.go`: imports `osinfo-go/osinfo` → `github.com/tuna2134/osinfo-go/osinfo`

The upstream `cmd/`, `examples/` and `_test.go` files are omitted because they
are not needed by gitea-actions-vm. The library itself is otherwise unmodified.

`go.mod` at the repository root pins it with:

    require github.com/tuna2134/osinfo-go v0.0.0
    replace github.com/tuna2134/osinfo-go => ./third_party/osinfo-go
