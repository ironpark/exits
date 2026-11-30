# Additive Overlays (`overlays/`)

`ts/` is 100% mechanically synced from upstream `microsoft/TypeScript/tsc/internal` and must **never** be edited manually.

If `exits` ever needs access to an unexported symbol inside a synced package (e.g., `ts/checker`), add an additive Go file here instead of patching upstream files:

```text
overlays/
└── checker/
    └── exits_ext.go   # copied into ts/checker/exits_ext.go during sync
```

Because Go lets any file in the same package access unexported identifiers, additive overlay files eliminate merge conflicts when syncing new upstream commits.
