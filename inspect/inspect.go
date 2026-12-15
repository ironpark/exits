// Package inspect provides read-only semantic TypeScript analysis, module
// export and import discovery, cycle-safe type structure extraction, decorator
// inspection, and JSDoc parsing for generating downstream artifacts (JSON
// Schema, OpenAPI, Go/Rust/Python code, RPC stubs, and documentation).
package inspect

import (
	"strings"

	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/checker"
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/nodebuilder"
	"github.com/ironpark/exits/ts/printer"
)

// Inspector wraps an acquired *checker.Checker with high-level semantic
// extraction utilities. An Inspector must not outlive the WithChecker callback
// from which its Checker was acquired.
type Inspector struct {
	checker *checker.Checker
}

// New creates an Inspector bound to an acquired *checker.Checker.
func New(c *checker.Checker) *Inspector {
	return &Inspector{checker: c}
}

// Checker returns the underlying *checker.Checker for low-level queries.
func (in *Inspector) Checker() *checker.Checker {
	return in.checker
}

// JSDocTag represents a parsed @tag inside a JSDoc comment block.
type JSDocTag struct {
	Name string
	Text string
}

// JSDocInfo contains the extracted description and @tags from a node's JSDoc comments.
type JSDocInfo struct {
	Description string
	Tags        []JSDocTag
}

// HasTag reports whether a JSDoc tag with the given name (without leading '@') is present.
func (j JSDocInfo) HasTag(name string) bool {
	for _, t := range j.Tags {
		if t.Name == name {
			return true
		}
	}
	return false
}

// Tag returns the first JSDocTag matching name (without leading '@').
func (j JSDocInfo) Tag(name string) (JSDocTag, bool) {
	for _, t := range j.Tags {
		if t.Name == name {
			return t, true
		}
	}
	return JSDocTag{}, false
}

// ParamDoc returns the JSDoc description associated with a `@param` tag for the
// given parameter name (supporting `@param name desc`, `@param name - desc`,
// and `@param {Type} name - desc`).
func (j JSDocInfo) ParamDoc(name string) string {
	for _, t := range j.Tags {
		if t.Name != "param" && t.Name != "arg" && t.Name != "argument" {
			continue
		}
		pName, desc := splitParamTag(t.Text)
		if pName == name {
			return desc
		}
	}
	return ""
}

func splitParamTag(text string) (paramName, desc string) {
	s := strings.TrimSpace(text)
	// Strip optional JSDoc `{Type}` prefix.
	if strings.HasPrefix(s, "{") {
		if end := strings.IndexByte(s, '}'); end >= 0 {
			s = strings.TrimSpace(s[end+1:])
		}
	}
	if s == "" {
		return "", ""
	}
	idx := strings.IndexAny(s, " \t\r\n")
	if idx < 0 {
		return strings.Trim(s, "[]"), ""
	}
	rawName := strings.Trim(s[:idx], "[]")
	if eq := strings.IndexByte(rawName, '='); eq >= 0 {
		rawName = rawName[:eq]
	}
	rest := strings.TrimSpace(s[idx+1:])
	rest = strings.TrimPrefix(rest, "-")
	return rawName, strings.TrimSpace(rest)
}

// DecoratorInfo describes a TypeScript decorator (`@Name` or `@Name(arg1, arg2)`).
type DecoratorInfo struct {
	Name       string   // Decorator callee name (e.g. "Controller", "ns.Get")
	Expression string   // Full printed decorator expression without leading '@'
	Arguments  []string // Printed argument expressions when called (`@Dec(a, b)`)
	IsCall     bool
	Node       *ast.Node
}

// DecoratorsOf extracts all decorators attached to a class, method, property,
// accessor, or parameter declaration node.
func DecoratorsOf(node *ast.Node) []DecoratorInfo {
	if node == nil || !ast.CanHaveDecorators(node) {
		return nil
	}
	decs := node.Decorators()
	if len(decs) == 0 {
		return nil
	}
	sf := ast.GetSourceFileOfNode(node)
	p := printer.NewPrinter(printer.PrinterOptions{
		NewLine:          core.NewLineKindLF,
		NeverAsciiEscape: true,
	}, printer.PrintHandlers{}, nil)

	out := make([]DecoratorInfo, 0, len(decs))
	for _, d := range decs {
		expr := d.Expression()
		if expr == nil {
			continue
		}
		info := DecoratorInfo{
			Expression: strings.TrimSpace(p.Emit(expr, sf)),
			Node:       d,
		}
		if expr.Kind == ast.KindCallExpression {
			call := expr.AsCallExpression()
			info.IsCall = true
			if call.Expression != nil {
				info.Name = strings.TrimSpace(p.Emit(call.Expression, sf))
			}
			if call.Arguments != nil {
				for _, arg := range call.Arguments.Nodes {
					info.Arguments = append(info.Arguments, strings.TrimSpace(p.Emit(arg, sf)))
				}
			}
		} else {
			info.Name = info.Expression
		}
		out = append(out, info)
	}
	return out
}

// ExportedSymbol describes a single symbol exported from a TypeScript module,
// with re-export aliases resolved and both value/type-space metadata populated.
type ExportedSymbol struct {
	Name         string
	Symbol       *ast.Symbol   // Resolved target symbol (after following aliases)
	LocalSymbol  *ast.Symbol   // Original export symbol before alias resolution
	Declaration  *ast.Node     // Primary AST declaration node (if any)
	Type         *checker.Type // Primary type (DeclaredType for interface/type/enum/class; ValueType for const/function)
	DeclaredType *checker.Type // Type-space type (non-nil when Symbol has SymbolFlagsType)
	ValueType    *checker.Type // Value-space type (non-nil when Symbol has SymbolFlagsValue, e.g. typeof Enum / typeof Class)
	IsTypeOnly   bool
	IsDefault    bool
	JSDoc        JSDocInfo
	Decorators   []DecoratorInfo
}

// Exports returns all exported symbols of a module source file, resolving
// re-export aliases (`export { Foo } from "./other"`) automatically.
func (in *Inspector) Exports(sf *ast.SourceFile) []ExportedSymbol {
	if sf == nil || in.checker == nil {
		return nil
	}
	modSym := sf.Symbol
	if modSym == nil {
		modSym = in.checker.GetSymbolAtLocation(sf.AsNode())
	}
	if modSym == nil {
		return nil
	}

	rawExports := in.checker.GetExportsOfModule(modSym)
	out := make([]ExportedSymbol, 0, len(rawExports))
	for _, sym := range rawExports {
		resolved := sym
		if sym.Flags()&ast.SymbolFlagsAlias != 0 {
			if target := in.checker.GetAliasedSymbol(sym); target != nil && target != in.checker.GetUnknownSymbol() {
				resolved = target
			}
		}

		decl := primaryDeclaration(resolved)
		flags := resolved.Flags()
		hasValue := flags&ast.SymbolFlagsValue != 0
		hasType := flags&ast.SymbolFlagsType != 0
		isTypeOnly := !hasValue && hasType

		var declaredType, valueType *checker.Type
		if hasType {
			declaredType = in.checker.GetDeclaredTypeOfSymbol(resolved)
		}
		if hasValue {
			if decl != nil {
				valueType = in.checker.GetTypeOfSymbolAtLocation(resolved, decl)
			} else {
				valueType = in.checker.GetTypeOfSymbol(resolved)
			}
		}

		primaryType := valueType
		if hasType && (isTypeOnly || flags&(ast.SymbolFlagsEnum|ast.SymbolFlagsClass) != 0) {
			primaryType = declaredType
		}
		if primaryType == nil {
			primaryType = declaredType
		}

		var doc JSDocInfo
		var decs []DecoratorInfo
		if decl != nil {
			doc = JSDocOf(decl)
			decs = DecoratorsOf(decl)
		}

		out = append(out, ExportedSymbol{
			Name:         sym.Name(),
			Symbol:       resolved,
			LocalSymbol:  sym,
			Declaration:  decl,
			Type:         primaryType,
			DeclaredType: declaredType,
			ValueType:    valueType,
			IsTypeOnly:   isTypeOnly,
			IsDefault:    sym.Name() == "default",
			JSDoc:        doc,
			Decorators:   decs,
		})
	}
	return out
}

// ExpandTypeToAST materializes a resolved *checker.Type (including computed
// utility types such as Pick, Omit, ReturnType, or mapped types) into a
// printable *ast.TypeNode, expanding top-level type aliases.
func (in *Inspector) ExpandTypeToAST(t *checker.Type, enclosing *ast.Node) *ast.TypeNode {
	if t == nil || in.checker == nil {
		return nil
	}
	flags := nodebuilder.FlagsNoTruncation | nodebuilder.FlagsIgnoreErrors | nodebuilder.FlagsInTypeAlias
	return in.checker.TypeToTypeNode(t, enclosing, flags, nil)
}

// Walk traverses an AST subtree in pre-order. Returning false from fn stops
// descending into the current node's children.
func Walk(root *ast.Node, fn func(node *ast.Node) bool) {
	if root == nil || fn == nil {
		return
	}
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if !fn(n) {
			return false
		}
		n.ForEachChild(visit)
		return false
	}
	visit(root)
}

// JSDocOf extracts structured JSDoc description text and @tags attached to node.
func JSDocOf(node *ast.Node) JSDocInfo {
	if node == nil {
		return JSDocInfo{}
	}
	sf := ast.GetSourceFileOfNode(node)
	docs := node.JSDoc(sf)
	if len(docs) == 0 {
		// VariableDeclarations often carry JSDoc on their enclosing VariableStatement.
		if node.Kind == ast.KindVariableDeclaration && node.Parent != nil && node.Parent.Parent != nil && node.Parent.Parent.Kind == ast.KindVariableStatement {
			docs = node.Parent.Parent.JSDoc(sf)
		}
	}
	if len(docs) == 0 {
		return JSDocInfo{}
	}

	var descParts []string
	var tags []JSDocTag
	for _, docNode := range docs {
		if docNode.Kind != ast.KindJSDoc {
			continue
		}
		jd := docNode.AsJSDoc()
		if txt := flattenCommentList(jd.Comment); txt != "" {
			descParts = append(descParts, txt)
		}
		if jd.Tags != nil {
			for _, tagNode := range jd.Tags.Nodes {
				tagName := ""
				if tn := tagNode.TagName(); tn != nil {
					tagName = tn.Text()
				}
				tagText := flattenCommentList(tagNode.CommentList())
				if tagNode.Kind == ast.KindJSDocParameterTag {
					paramTag := tagNode.AsJSDocParameterOrPropertyTag()
					if paramTag != nil && paramTag.Name() != nil {
						pName := paramTag.Name().Text()
						if tagText != "" {
							tagText = pName + " " + tagText
						} else {
							tagText = pName
						}
					}
				}
				tags = append(tags, JSDocTag{
					Name: tagName,
					Text: tagText,
				})
			}
		}
	}
	return JSDocInfo{
		Description: strings.Join(descParts, "\n"),
		Tags:        tags,
	}
}

func flattenCommentList(list *ast.NodeList) string {
	if list == nil || len(list.Nodes) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, n := range list.Nodes {
		if n == nil {
			continue
		}
		switch n.Kind {
		case ast.KindJSDocText:
			sb.WriteString(n.Text())
		default:
			if txt := n.Text(); txt != "" {
				sb.WriteString(txt)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func primaryDeclaration(sym *ast.Symbol) *ast.Node {
	if sym == nil {
		return nil
	}
	if vd := sym.ValueDeclaration(); vd != nil {
		return vd
	}
	if decls := sym.Declarations(); len(decls) > 0 {
		return decls[0]
	}
	return nil
}
