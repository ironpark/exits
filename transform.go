package exits

import (
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/printer"
)

// Transform runs a custom AST visitor transformation over sf and prints the
// transformed TypeScript code using a fresh EmitContext.
//
// Inside visit, call `visitor.VisitEachChild(node)` to recurse into children
// before or after replacing nodes using `ec.Factory`.
func Transform(
	sf *ast.SourceFile,
	visit func(ec *printer.EmitContext, visitor *ast.NodeVisitor, node *ast.Node) *ast.Node,
) string {
	if sf == nil || visit == nil {
		return ""
	}
	ec := printer.NewEmitContext()
	var visitor *ast.NodeVisitor
	visitor = ec.NewNodeVisitor(func(node *ast.Node) *ast.Node {
		return visit(ec, visitor, node)
	})
	transformed := visitor.VisitSourceFile(sf)
	p := printer.NewPrinter(printer.PrinterOptions{
		NewLine:          core.NewLineKindLF,
		NeverAsciiEscape: true,
	}, printer.PrintHandlers{}, ec)
	return p.EmitSourceFile(transformed)
}
