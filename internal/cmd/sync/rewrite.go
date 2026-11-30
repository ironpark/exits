package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

type byteReplacement struct {
	start int
	end   int
	value string
}

// rewriteGoImports parses only the import declarations of a Go source file and
// rewrites import paths starting with oldPrefix to newPrefix via exact byte
// offsets. Comments, build tags, go:embed directives, and formatting are
// preserved byte-for-byte.
func rewriteGoImports(filename string, src []byte, upstreamModule, oldPrefix, newPrefix string) ([]byte, int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return nil, 0, fmt.Errorf("parse imports in %s: %w", filename, err)
	}

	var reps []byteReplacement
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, 0, fmt.Errorf("unquote import %s in %s: %w", imp.Path.Value, filename, err)
		}

		var rewritten string
		switch {
		case strings.HasPrefix(importPath, oldPrefix):
			rewritten = newPrefix + strings.TrimPrefix(importPath, oldPrefix)
		case importPath == strings.TrimSuffix(oldPrefix, "/"):
			rewritten = strings.TrimSuffix(newPrefix, "/")
		case importPath == upstreamModule || strings.HasPrefix(importPath, upstreamModule+"/"):
			return nil, 0, fmt.Errorf("unexpected upstream import %q in %s (expected prefix %q)", importPath, filename, oldPrefix)
		default:
			continue
		}

		start := fset.Position(imp.Path.Pos()).Offset
		end := fset.Position(imp.Path.End()).Offset
		reps = append(reps, byteReplacement{
			start: start,
			end:   end,
			value: strconv.Quote(rewritten),
		})
	}

	if len(reps) == 0 {
		return src, 0, nil
	}

	sort.Slice(reps, func(i, j int) bool {
		return reps[i].start < reps[j].start
	})

	var out bytes.Buffer
	out.Grow(len(src) + len(reps)*16)
	cursor := 0
	for _, r := range reps {
		out.Write(src[cursor:r.start])
		out.WriteString(r.value)
		cursor = r.end
	}
	out.Write(src[cursor:])
	return out.Bytes(), len(reps), nil
}
