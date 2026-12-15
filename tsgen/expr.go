package tsgen

import "github.com/ironpark/exits/ts/ast"

// ObjectProp represents a `key: value` entry inside an ObjectExpr literal.
type ObjectProp struct {
	Key   string
	Value *ast.Expression
}

// Ident creates an identifier expression (`name`).
func (b *FileBuilder) Ident(name string) *ast.Expression {
	return b.factory.NewIdentifier(name)
}

// LiteralExpr creates a runtime literal expression (string, number, bool, or null).
func (b *FileBuilder) LiteralExpr(v any) *ast.Expression {
	if v == nil {
		return b.factory.NewToken(ast.KindNullKeyword)
	}
	return b.valueExpr(v)
}

// PropAccess creates a property access chain (`obj.prop1.prop2`).
func (b *FileBuilder) PropAccess(obj *ast.Expression, props ...string) *ast.Expression {
	cur := obj
	for _, prop := range props {
		cur = b.factory.NewPropertyAccessExpression(cur, nil, b.factory.NewIdentifier(prop), ast.NodeFlagsNone)
	}
	return cur
}

// Call creates a function or method call expression (`callee(arg1, arg2)`).
func (b *FileBuilder) Call(callee *ast.Expression, args ...*ast.Expression) *ast.Expression {
	return b.factory.NewCallExpression(callee, nil, nil, b.factory.NewNodeList(args), ast.NodeFlagsNone)
}

// CallGeneric creates a generic call expression (`callee<T1, T2>(arg1, arg2)`).
func (b *FileBuilder) CallGeneric(callee *ast.Expression, typeArgs []*ast.TypeNode, args ...*ast.Expression) *ast.Expression {
	var targs *ast.NodeList
	if len(typeArgs) > 0 {
		targs = b.factory.NewNodeList(typeArgs)
	}
	return b.factory.NewCallExpression(callee, nil, targs, b.factory.NewNodeList(args), ast.NodeFlagsNone)
}

// ArrayExpr creates an array literal expression (`[e1, e2, ...]`).
func (b *FileBuilder) ArrayExpr(elems ...*ast.Expression) *ast.Expression {
	return b.factory.NewArrayLiteralExpression(b.factory.NewNodeList(elems), false)
}

// ObjectExpr creates an object literal expression (`{ k1: v1, k2: v2 }`).
func (b *FileBuilder) ObjectExpr(props ...ObjectProp) *ast.Expression {
	assignments := make([]*ast.Node, 0, len(props))
	for _, p := range props {
		assignments = append(assignments, b.factory.NewPropertyAssignment(nil, b.propertyName(p.Key), nil, nil, p.Value))
	}
	return b.factory.NewObjectLiteralExpression(b.factory.NewNodeList(assignments), len(props) > 1)
}

// ReturnStmt creates a `return <expr>;` statement (or `return;` if expr is nil).
func (b *FileBuilder) ReturnStmt(expr *ast.Expression) *ast.Statement {
	return b.factory.NewReturnStatement(expr)
}
