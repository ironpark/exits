// Package exits exposes the Go-native TypeScript compiler (TypeScript 7) as an
// ergonomic, go-gettable Go library for TypeScript code generation, type-aware
// static analysis, and artifact extraction.
//
// exits follows a 2-layer hybrid architecture:
//   - Layer 1 (github.com/ironpark/exits/ts/...): 100% mechanically synced raw
//     compiler packages (ast, parser, checker, compiler, printer, vfs, ...).
//   - Layer 2 (exits, tsgen, inspect): stable, idiomatic Go APIs tailored to
//     project loading/type-checking, TypeScript code generation, and semantic extraction.
package exits

import (
	"context"
	"fmt"
	"strings"

	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/format"
	"github.com/ironpark/exits/ts/ls/lsutil"
	"github.com/ironpark/exits/ts/parser"
	"github.com/ironpark/exits/ts/printer"
	"github.com/ironpark/exits/ts/transpile"
	"github.com/ironpark/exits/ts/tspath"
)

// TypeScriptVersion returns the version string of the synced upstream TypeScript compiler.
func TypeScriptVersion() string {
	return core.Version()
}

// ParseOption configures ParseFile.
type ParseOption func(*parseConfig)

type parseConfig struct {
	scriptKind core.ScriptKind
	forceESM   bool
}

// WithScriptKind overrides the ScriptKind inferred from the file extension.
func WithScriptKind(kind core.ScriptKind) ParseOption {
	return func(c *parseConfig) {
		c.scriptKind = kind
	}
}

// WithForceExternalModule forces the parsed file to be treated as an ES module.
func WithForceExternalModule(force bool) ParseOption {
	return func(c *parseConfig) {
		c.forceESM = force
	}
}

// ParseFile parses a single TypeScript/TSX/JavaScript source string into an
// *ast.SourceFile without touching the filesystem.
func ParseFile(fileName string, source string, opts ...ParseOption) *ast.SourceFile {
	cfg := parseConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if fileName == "" {
		fileName = "index.ts"
	}
	rooted := normalizeVirtualFile(fileName)
	scriptKind := cfg.scriptKind
	if scriptKind == core.ScriptKindUnknown {
		scriptKind = core.EnsureScriptKindFromFileName(rooted)
	}
	parseOpts := ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.CaseSensitive.PathKey(rooted.AsPath()),
		ExternalModuleIndicatorOptions: ast.ExternalModuleIndicatorOptions{
			JSX:   scriptKind == core.ScriptKindTSX || scriptKind == core.ScriptKindJSX,
			Force: cfg.forceESM,
		},
	}
	return parser.ParseSourceFile(parseOpts, source, scriptKind)
}

// PrintOption configures PrintNode.
type PrintOption func(*printConfig)

type printConfig struct {
	printerOptions printer.PrinterOptions
	sourceFile     *ast.SourceFile
	emitContext    *printer.EmitContext
}

// WithPrinterOptions sets low-level ts/printer.PrinterOptions.
func WithPrinterOptions(opts printer.PrinterOptions) PrintOption {
	return func(c *printConfig) {
		c.printerOptions = opts
	}
}

// WithSourceFile provides the originating *ast.SourceFile for comment/trivia preservation.
func WithSourceFile(sf *ast.SourceFile) PrintOption {
	return func(c *printConfig) {
		c.sourceFile = sf
	}
}

// WithEmitContext attaches an EmitContext (required to emit synthetic comments or transforms).
func WithEmitContext(ec *printer.EmitContext) PrintOption {
	return func(c *printConfig) {
		c.emitContext = ec
	}
}

// PrintNode renders any *ast.Node (such as an *ast.SourceFile, declaration,
// statement, expression, or type node) into TypeScript source code.
func PrintNode(node *ast.Node, opts ...PrintOption) string {
	if node == nil {
		return ""
	}
	cfg := printConfig{
		printerOptions: printer.PrinterOptions{
			NewLine:          core.NewLineKindLF,
			NeverAsciiEscape: true,
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	p := printer.NewPrinter(cfg.printerOptions, printer.PrintHandlers{}, cfg.emitContext)
	if node.Kind == ast.KindSourceFile {
		return p.EmitSourceFile(node.AsSourceFile())
	}
	return p.Emit(node, cfg.sourceFile)
}

// FormatOption configures FormatSource.
type FormatOption func(*lsutil.FormatCodeSettings)

// WithIndentSize sets the indentation width (default: 4).
func WithIndentSize(size int) FormatOption {
	return func(s *lsutil.FormatCodeSettings) {
		s.IndentSize = size
		s.TabSize = size
	}
}

// WithNewLine sets the line ending character (default: "\n").
func WithNewLine(nl string) FormatOption {
	return func(s *lsutil.FormatCodeSettings) {
		s.NewLineCharacter = nl
	}
}

// FormatSource formats TypeScript/TSX source text using the compiler's built-in formatter.
func FormatSource(ctx context.Context, fileName string, source string, opts ...FormatOption) string {
	settings := lsutil.GetDefaultFormatCodeSettings()
	for _, opt := range opts {
		if opt != nil {
			opt(&settings)
		}
	}
	sf := ParseFile(fileName, source)
	fctx := format.WithFormatCodeSettings(ctx, settings, settings.NewLineCharacter)
	edits := format.FormatDocument(fctx, sf)
	if len(edits) == 0 {
		return source
	}
	return core.ApplyBulkEdits(source, edits)
}

// TranspileOption configures single-file Transpile and TranspileDeclaration calls.
type TranspileOption func(*transpile.Options)

// WithTranspileFileName sets the virtual filename (controls .ts/.tsx/module behavior).
func WithTranspileFileName(name string) TranspileOption {
	return func(o *transpile.Options) {
		o.FileName = name
	}
}

// WithTranspileCompilerOptions sets base CompilerOptions for single-file transpilation.
func WithTranspileCompilerOptions(opts *core.CompilerOptions) TranspileOption {
	return func(o *transpile.Options) {
		o.CompilerOptions = opts
	}
}

// WithTranspileDiagnostics enables reporting syntactic and option diagnostics.
func WithTranspileDiagnostics(report bool) TranspileOption {
	return func(o *transpile.Options) {
		o.ReportDiagnostics = report
	}
}

// Transpile transpiles a single TypeScript source file to JavaScript.
func Transpile(ctx context.Context, source string, opts ...TranspileOption) (*transpile.Output, error) {
	o := transpile.Options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	out := transpile.TranspileModule(ctx, source, o)
	if out == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("transpile returned nil output")
	}
	return out, nil
}

// TranspileDeclaration emits a standalone .d.ts declaration file from a single TypeScript source file.
func TranspileDeclaration(ctx context.Context, source string, opts ...TranspileOption) (*transpile.Output, error) {
	o := transpile.Options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	out := transpile.TranspileDeclaration(ctx, source, o)
	if out == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("transpile declaration returned nil output")
	}
	return out, nil
}

func normalizeVirtualFile(fileName string) tspath.RootedFilePath {
	clean := strings.ReplaceAll(fileName, "\\", "/")
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	return tspath.RootedFilePathFromNormalized(clean)
}
