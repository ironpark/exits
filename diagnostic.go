package exits

import (
	"context"
	"fmt"

	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/diagnostics"
	"github.com/ironpark/exits/ts/diagnosticwriter"
	"github.com/ironpark/exits/ts/locale"
	"github.com/ironpark/exits/ts/scanner"
)

// Diagnostic is a human- and machine-friendly TypeScript compiler diagnostic
// with resolved 1-based start and end line/column coordinates.
type Diagnostic struct {
	File      string
	Line      int // 1-based start line number (0 if not associated with a file)
	Column    int // 1-based start UTF-16 column number (0 if not associated with a file)
	EndLine   int // 1-based end line number
	EndColumn int // 1-based end UTF-16 column number
	Length    int // Byte length of the diagnostic span
	Code      int32
	Category  string
	Message   string
	Raw       *ast.Diagnostic
}

// IsError reports whether this diagnostic has category "error".
func (d Diagnostic) IsError() bool {
	return d.Category == "error"
}

// String formats the diagnostic in standard tsc-like form.
func (d Diagnostic) String() string {
	if d.File != "" && d.Line > 0 {
		return fmt.Sprintf("%s:%d:%d - %s TS%d: %s", d.File, d.Line, d.Column, d.Category, d.Code, d.Message)
	}
	return fmt.Sprintf("%s TS%d: %s", d.Category, d.Code, d.Message)
}

// HasErrors reports whether any diagnostic in diags has category "error".
func HasErrors(diags []Diagnostic) bool {
	for _, d := range diags {
		if d.IsError() {
			return true
		}
	}
	return false
}

// ErrorsOnly returns a slice containing only error-category diagnostics.
func ErrorsOnly(diags []Diagnostic) []Diagnostic {
	var out []Diagnostic
	for _, d := range diags {
		if d.IsError() {
			out = append(out, d)
		}
	}
	return out
}

// Diagnostics collects options, syntactic, global, and semantic diagnostics for
// the entire project.
func (p *Project) Diagnostics(ctx context.Context) []Diagnostic {
	var raw []*ast.Diagnostic
	raw = append(raw, p.program.GetOptionsDiagnostics()...)
	raw = append(raw, p.program.GetSyntacticDiagnostics(ctx, nil)...)
	raw = append(raw, p.program.GetGlobalDiagnostics(ctx)...)
	raw = append(raw, p.program.GetSemanticDiagnostics(ctx, nil)...)

	out := make([]Diagnostic, 0, len(raw))
	for _, d := range raw {
		out = append(out, FormatDiagnostic(d))
	}
	return out
}

// FileDiagnostics collects syntactic and semantic diagnostics for a single source file.
func (p *Project) FileDiagnostics(ctx context.Context, file *ast.SourceFile) []Diagnostic {
	if file == nil {
		return nil
	}
	var raw []*ast.Diagnostic
	raw = append(raw, p.program.GetSyntacticDiagnostics(ctx, file)...)
	raw = append(raw, p.program.GetSemanticDiagnostics(ctx, file)...)

	out := make([]Diagnostic, 0, len(raw))
	for _, d := range raw {
		out = append(out, FormatDiagnostic(d))
	}
	return out
}

// FormatDiagnostic converts a raw *ast.Diagnostic into a Diagnostic with
// 1-based start/end line and column positions and a flattened message string.
func FormatDiagnostic(d *ast.Diagnostic) Diagnostic {
	if d == nil {
		return Diagnostic{}
	}
	wrapped := diagnosticwriter.WrapASTDiagnostic(d)
	msg := diagnosticwriter.FlattenDiagnosticMessage(wrapped, "\n", locale.Default)

	res := Diagnostic{
		Length:   d.Len(),
		Code:     d.Code(),
		Category: categoryString(d.Category()),
		Message:  msg,
		Raw:      d,
	}
	if sf := d.File(); sf != nil {
		res.File = sf.FileName().AsString()
		line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, d.Pos())
		res.Line = line + 1
		res.Column = int(col) + 1
		endLine, endCol := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, d.End())
		res.EndLine = endLine + 1
		res.EndColumn = int(endCol) + 1
	}
	return res
}

func categoryString(cat diagnostics.Category) string {
	switch cat {
	case diagnostics.CategoryError:
		return "error"
	case diagnostics.CategoryWarning:
		return "warning"
	case diagnostics.CategorySuggestion:
		return "suggestion"
	default:
		return "message"
	}
}
