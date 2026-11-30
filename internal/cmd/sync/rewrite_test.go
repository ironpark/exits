package main

import (
	"strings"
	"testing"
)

func TestRewriteGoImports(t *testing.T) {
	src := `//go:build !noembed

package sample

// See https://github.com/microsoft/TypeScript/tsc/issues/1234
import (
	"fmt"
	json "github.com/microsoft/TypeScript/tsc/internal/json"
	"github.com/microsoft/TypeScript/tsc/internal/ast"
	_ "github.com/microsoft/TypeScript/tsc/internal/bundled"
)

const url = "github.com/microsoft/TypeScript/tsc/internal/ast"
`
	got, n, err := rewriteGoImports(
		"sample.go",
		[]byte(src),
		"github.com/microsoft/TypeScript/tsc",
		"github.com/microsoft/TypeScript/tsc/internal/",
		"github.com/ironpark/exits/ts/",
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 rewrites, got %d", n)
	}
	out := string(got)
	for _, want := range []string{
		`//go:build !noembed`,
		`// See https://github.com/microsoft/TypeScript/tsc/issues/1234`,
		`json "github.com/ironpark/exits/ts/json"`,
		`"github.com/ironpark/exits/ts/ast"`,
		`_ "github.com/ironpark/exits/ts/bundled"`,
		`const url = "github.com/microsoft/TypeScript/tsc/internal/ast"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q\ngot:\n%s", want, out)
		}
	}
}

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pattern string
		target  string
		want    bool
	}{
		{"lsp/*.go", "lsp/server.go", true},
		{"lsp/*.go", "lsp/lsproto/lsproto.go", false},
		{"**/*_test.go", "ast/ast_test.go", true},
		{"**/*_test.go", "ast/ast.go", false},
		{"**/generate.go", "diagnostics/generate.go", true},
		{"**/testdata/**", "parser/testdata/foo.ts", true},
	}
	for _, tc := range cases {
		if got := matchGlob(tc.pattern, tc.target); got != tc.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.target, got, tc.want)
		}
	}
}
