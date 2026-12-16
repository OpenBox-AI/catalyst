# Third-party Go libraries linked for exact checks

Exact rule checks are CEL expressions evaluated in-process by `internal/constraints/celcheck`.
These libraries are linked into the `openbox` binary for that and are not under the root `LICENSE`.
The versions are pinned in `go.mod` / `go.sum`.

| Module | Licence | Why it is linked |
|---|---|---|
| `github.com/google/cel-go` | Apache-2.0 | the CEL parser, type checker and evaluator |
| `cel.dev/expr` | Apache-2.0 | CEL's expression types (cel-go dependency) |
| `github.com/antlr4-go/antlr/v4` | BSD-3-Clause | the CEL grammar's parser runtime (cel-go dependency) |
| `google.golang.org/genproto/googleapis/api` | Apache-2.0 | expression protos (cel-go dependency) |
| `google.golang.org/protobuf` | BSD-3-Clause | protobuf runtime (cel-go dependency) |
| `golang.org/x/text`, `golang.org/x/exp` | BSD-3-Clause | text formatting and generic helpers (cel-go dependencies) |

`cel-go` releases after v0.31.0 moved to the module path `cel.dev/cel-go`; this repository pins the last
`github.com/google/cel-go` release.
