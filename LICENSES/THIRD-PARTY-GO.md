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

## Catalyst proof engine

The sources and tests under `internal/safety/proof` derive in part from
[DefenseClaw 1.0.13](https://github.com/cisco-ai-defense/defenseclaw/tree/e25ca82175a943b4969121d194819a6ab0cff551)
at commit `e25ca82175a943b4969121d194819a6ab0cff551`. The derived packages
include the proof types and table, `shell`, `pwsh`, `pwshscript`, `effects`,
`effects/fsres`, `facts`, `rules`, `semantic`, `semantic/factspb`, `pack`
(including its default policy files), the adapted evidence assembly, and the
private helpers under `internal` for text folding, awk parsing, bounds,
fixture paths, home resolution, regular expressions, path identity, protected
sets, Windows paths and quoting, and work accounting. OpenBox AI modified
these sources in 2026 for Catalyst. The [Apache License 2.0](../LICENSE)
applies. The relevant portion of the upstream NOTICE follows.

```text
DefenseClaw
Copyright 2026 Cisco Systems, Inc. and its affiliates

This product includes software developed at Cisco Systems, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```

The PowerShell parser in `internal/safety/proof/pwsh` also includes a port of
the Microsoft PowerShell v7.6.6 parser at commit
`f260eb9c31ec72c5282f98e5ea24d9be4f8d7536`. The upstream distribution records
SHA-256 `7c77a44a8acd9b41fdc209864a8016b3d430b5d0e09309818d5b7444336df744`
for its [MIT licence](https://github.com/PowerShell/PowerShell/blob/v7.6.6/LICENSE.txt).

```text
Copyright (c) Microsoft Corporation.

MIT License

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED *AS IS*, WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
