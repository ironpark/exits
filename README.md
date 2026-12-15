# ExiTS

**EX**pose **I**nternal **T**ype**S**cript — a maintainable, `go get`-able Go library exposing the Go-native TypeScript 7 compiler (`github.com/microsoft/TypeScript/tsc`) for:

1. **Static Analysis, Type Checking & Transforms (`exits`)**: Parse, print, format, transpile, and transform TypeScript files, or load full `tsconfig.json` and zero-disk virtual projects (`exits.Open`, `exits.NewVirtual`, `exits.NewFromFS`, `exits.WithOverlay`) with embedded `lib.*.d.ts`, incremental `UpdateFile`, parallel `ForEachFileParallel`, safe `WithChecker` leasing, diagnostic spans, and in-memory `.js` / `.d.ts` emit.
2. **TypeScript Code Generation (`tsgen`)**: Generate valid, formatted `.ts` / `.d.ts` files (interfaces, types, enums, constants, functions, re-exports, auto-merged imports) from Go structs (`reflect` or `go/types`, including generics, `json:",string"`, `json.RawMessage`, `encoding.TextMarshaler`) or declarative AST builders backed by TypeScript's real `NodeFactory`, `EmitContext`, and `Printer`.
3. **Read-Only Semantic Extraction (`inspect`)**: Resolve module exports/aliases and import dependency graphs (`Imports`), JSDoc `@param`/tags, decorators, class inheritance, labeled tuples, built-in types (`Date`, `Map`, `Set`, `RegExp`, TypedArrays), cycle-safe semantic type graphs (`DescribeType`), and utility type AST expansion (`ExpandTypeToAST`).

## Architecture (2-Layer Hybrid)

```text
github.com/ironpark/exits
├── exits.go / project.go / diagnostic.go / transform.go   # Layer 2: Core parsing, Project, Checker leasing, Emit, Transform
├── tsgen/                                                 # Layer 2: Declarative TS code generator & Go -> TS mapper
├── inspect/                                               # Layer 2: Read-only export resolver, cycle-safe TypeInfo IR & JSDoc
│
├── ts/                                                    # Layer 1: 100% mechanically synced upstream tsc/internal/* (DO NOT EDIT)
├── overlays/                                              # Additive *_exits.go files injected into ts/<pkg>/ during sync (zero patch conflicts)
├── upstream.json                                          # Pinned upstream commit/ref & exclusion rules
└── internal/cmd/sync/                                     # Deterministic sparse-checkout + go/ast import rewriter
```

## Installation

```bash
go get github.com/ironpark/exits
```

## Quick Start

### 1. Generate TypeScript from Go Structs (`tsgen`)

```go
fb := tsgen.NewFile(tsgen.WithIndentSize(2))
mapper := tsgen.NewGoMapper()
mapper.AddType(fb, Order{})
code, err := fb.Render()
```

See [examples/go_to_ts/main.go](examples/go_to_ts/main.go).

### 2. Static Analysis & Type Checking (`exits`)

```go
proj, err := exits.NewVirtual(ctx, map[string]string{
    "index.ts": `export const x: number = "oops";`,
})
for _, d := range proj.Diagnostics(ctx) {
    fmt.Println(d.String())
}
```

See [examples/static_analysis/main.go](examples/static_analysis/main.go).

### 3. Extract Semantic Types to JSON Schema / Custom Outputs (`inspect`)

```go
err = proj.WithCheckerForFile(ctx, sf, func(c *checker.Checker) error {
    in := inspect.New(c)
    for _, exp := range in.Exports(sf) {
        info := in.DescribeType(exp.Type, exp.Declaration)
        // Walk info.Kind, info.Properties, info.Elements, info.Signatures, info.IndexInfos...
    }
    return nil
})
```

See [examples/ts_to_jsonschema/main.go](examples/ts_to_jsonschema/main.go).

## Syncing Upstream TypeScript

```bash
# Re-sync the commit pinned in upstream.json
make sync

# Update to the latest microsoft/TypeScript main commit and update upstream.json
make sync-latest

# Cross-compile darwin/linux/windows and run race-enabled tests
make build-all
make test-race
```

## License

Apache-2.0. Synced compiler code under `ts/` retains upstream copyright and license terms from `microsoft/TypeScript` (see `ts/LICENSE`).
