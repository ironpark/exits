package tsgen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ironpark/exits/ts/ast"
)

// Primitive and built-in keyword TypeNodes.
func (b *FileBuilder) String() *ast.TypeNode    { return b.factory.NewKeywordTypeNode(ast.KindStringKeyword) }
func (b *FileBuilder) Number() *ast.TypeNode    { return b.factory.NewKeywordTypeNode(ast.KindNumberKeyword) }
func (b *FileBuilder) Boolean() *ast.TypeNode   { return b.factory.NewKeywordTypeNode(ast.KindBooleanKeyword) }
func (b *FileBuilder) BigInt() *ast.TypeNode    { return b.factory.NewKeywordTypeNode(ast.KindBigIntKeyword) }
func (b *FileBuilder) Symbol() *ast.TypeNode    { return b.factory.NewKeywordTypeNode(ast.KindSymbolKeyword) }
func (b *FileBuilder) Void() *ast.TypeNode      { return b.factory.NewKeywordTypeNode(ast.KindVoidKeyword) }
func (b *FileBuilder) Undefined() *ast.TypeNode { return b.factory.NewKeywordTypeNode(ast.KindUndefinedKeyword) }
func (b *FileBuilder) Null() *ast.TypeNode      { return b.factory.NewLiteralTypeNode(b.factory.NewToken(ast.KindNullKeyword)) }
func (b *FileBuilder) Any() *ast.TypeNode       { return b.factory.NewKeywordTypeNode(ast.KindAnyKeyword) }
func (b *FileBuilder) Unknown() *ast.TypeNode   { return b.factory.NewKeywordTypeNode(ast.KindUnknownKeyword) }
func (b *FileBuilder) Never() *ast.TypeNode     { return b.factory.NewKeywordTypeNode(ast.KindNeverKeyword) }
func (b *FileBuilder) Object() *ast.TypeNode    { return b.factory.NewKeywordTypeNode(ast.KindObjectKeyword) }

// StringLiteral creates a string literal type node (`"value"`).
func (b *FileBuilder) StringLiteral(v string) *ast.TypeNode {
	return b.factory.NewLiteralTypeNode(b.factory.NewStringLiteral(v, ast.TokenFlagsNone))
}

// NumberLiteral creates a numeric literal type node (`42`, `-1`, `3.14`).
func (b *FileBuilder) NumberLiteral(v float64) *ast.TypeNode {
	return b.factory.NewLiteralTypeNode(b.numberExpr(v))
}

// BoolLiteral creates a boolean literal type node (`true` or `false`).
func (b *FileBuilder) BoolLiteral(v bool) *ast.TypeNode {
	if v {
		return b.factory.NewLiteralTypeNode(b.factory.NewToken(ast.KindTrueKeyword))
	}
	return b.factory.NewLiteralTypeNode(b.factory.NewToken(ast.KindFalseKeyword))
}

// Literal converts a Go string, bool, or numeric value into a TypeScript literal TypeNode.
func (b *FileBuilder) Literal(v any) *ast.TypeNode {
	if v == nil {
		return b.Null()
	}
	return b.factory.NewLiteralTypeNode(b.valueExpr(v))
}

// Array creates `T[]`, automatically parenthesizing union, intersection, and
// function element types so precedence is preserved (e.g. `(string | number)[]`).
func (b *FileBuilder) Array(elem *ast.TypeNode) *ast.TypeNode {
	if elem == nil {
		elem = b.Unknown()
	}
	switch elem.Kind {
	case ast.KindUnionType, ast.KindIntersectionType, ast.KindFunctionType, ast.KindConstructorType:
		elem = b.factory.NewParenthesizedTypeNode(elem)
	}
	return b.factory.NewArrayTypeNode(elem)
}

// ReadonlyArray creates `ReadonlyArray<T>`.
func (b *FileBuilder) ReadonlyArray(elem *ast.TypeNode) *ast.TypeNode {
	return b.Ref("ReadonlyArray", elem)
}

// Tuple creates `[T1, T2, ...]`.
func (b *FileBuilder) Tuple(elems ...*ast.TypeNode) *ast.TypeNode {
	return b.factory.NewTupleTypeNode(b.factory.NewNodeList(elems))
}

// Union creates `T1 | T2 | ...`. Returns `never` if empty, or the sole element if len == 1.
func (b *FileBuilder) Union(types ...*ast.TypeNode) *ast.TypeNode {
	filtered := compactNodes(types)
	switch len(filtered) {
	case 0:
		return b.Never()
	case 1:
		return filtered[0]
	default:
		return b.factory.NewUnionTypeNode(b.factory.NewNodeList(filtered))
	}
}

// Intersection creates `T1 & T2 & ...`. Returns `unknown` if empty, or the sole element if len == 1.
func (b *FileBuilder) Intersection(types ...*ast.TypeNode) *ast.TypeNode {
	filtered := compactNodes(types)
	switch len(filtered) {
	case 0:
		return b.Unknown()
	case 1:
		return filtered[0]
	default:
		return b.factory.NewIntersectionTypeNode(b.factory.NewNodeList(filtered))
	}
}

// Nullable creates `T | null`.
func (b *FileBuilder) Nullable(t *ast.TypeNode) *ast.TypeNode {
	return b.Union(t, b.Null())
}

// Ref creates a type reference (`Name` or `Namespace.Name<Arg1, Arg2>`).
func (b *FileBuilder) Ref(name string, typeArgs ...*ast.TypeNode) *ast.TypeNode {
	var argList *ast.NodeList
	if len(typeArgs) > 0 {
		argList = b.factory.NewNodeList(typeArgs)
	}
	return b.factory.NewTypeReferenceNode(b.entityName(name), argList)
}

// Record creates `Record<K, V>`.
func (b *FileBuilder) Record(key, val *ast.TypeNode) *ast.TypeNode {
	return b.Ref("Record", key, val)
}

// Promise creates `Promise<T>`.
func (b *FileBuilder) Promise(t *ast.TypeNode) *ast.TypeNode {
	return b.Ref("Promise", t)
}

// Partial creates `Partial<T>`.
func (b *FileBuilder) Partial(t *ast.TypeNode) *ast.TypeNode {
	return b.Ref("Partial", t)
}

// ObjectLiteral creates an inline object type `{ a: string; b?: number; }`.
func (b *FileBuilder) ObjectLiteral(configure func(*InterfaceBuilder)) *ast.TypeNode {
	ib := &InterfaceBuilder{b: b}
	if configure != nil {
		configure(ib)
	}
	return b.factory.NewTypeLiteralNode(b.factory.NewNodeList(ib.members))
}

// FunctionType creates `(a: string, b?: number) => R`.
func (b *FileBuilder) FunctionType(params []Param, ret *ast.TypeNode) *ast.TypeNode {
	if ret == nil {
		ret = b.Void()
	}
	return b.factory.NewFunctionTypeNode(nil, b.buildParamList(params), ret)
}

func (b *FileBuilder) entityName(name string) *ast.Node {
	parts := strings.Split(name, ".")
	var cur *ast.Node = b.factory.NewIdentifier(parts[0])
	for _, part := range parts[1:] {
		cur = b.factory.NewQualifiedName(cur, b.factory.NewIdentifier(part))
	}
	return cur
}

func (b *FileBuilder) entityNameExpression(name string) *ast.Node {
	// For simple identifiers or dotted heritage names, Identifier/PropertyAccessExpression
	// is expected; Identifier suffices for single names, PropertyAccessExpression for dotted.
	parts := strings.Split(name, ".")
	var cur *ast.Node = b.factory.NewIdentifier(parts[0])
	for _, part := range parts[1:] {
		cur = b.factory.NewPropertyAccessExpression(cur, nil, b.factory.NewIdentifier(part), ast.NodeFlagsNone)
	}
	return cur
}

func (b *FileBuilder) valueExpr(v any) *ast.Node {
	switch x := v.(type) {
	case string:
		return b.factory.NewStringLiteral(x, ast.TokenFlagsNone)
	case bool:
		if x {
			return b.factory.NewToken(ast.KindTrueKeyword)
		}
		return b.factory.NewToken(ast.KindFalseKeyword)
	case int:
		return b.numberExpr(float64(x))
	case int8:
		return b.numberExpr(float64(x))
	case int16:
		return b.numberExpr(float64(x))
	case int32:
		return b.numberExpr(float64(x))
	case int64:
		return b.int64Expr(x)
	case uint:
		return b.factory.NewNumericLiteral(strconv.FormatUint(uint64(x), 10), ast.TokenFlagsNone)
	case uint64:
		return b.factory.NewNumericLiteral(strconv.FormatUint(x, 10), ast.TokenFlagsNone)
	case float32:
		return b.numberExpr(float64(x))
	case float64:
		return b.numberExpr(x)
	default:
		return b.factory.NewStringLiteral(fmt.Sprint(v), ast.TokenFlagsNone)
	}
}

func (b *FileBuilder) int64Expr(v int64) *ast.Node {
	if v < 0 {
		lit := b.factory.NewNumericLiteral(strconv.FormatInt(-v, 10), ast.TokenFlagsNone)
		return b.factory.NewPrefixUnaryExpression(ast.KindMinusToken, lit)
	}
	return b.factory.NewNumericLiteral(strconv.FormatInt(v, 10), ast.TokenFlagsNone)
}

func (b *FileBuilder) numberExpr(v float64) *ast.Node {
	if v < 0 {
		lit := b.factory.NewNumericLiteral(strconv.FormatFloat(-v, 'f', -1, 64), ast.TokenFlagsNone)
		return b.factory.NewPrefixUnaryExpression(ast.KindMinusToken, lit)
	}
	return b.factory.NewNumericLiteral(strconv.FormatFloat(v, 'f', -1, 64), ast.TokenFlagsNone)
}

func compactNodes(nodes []*ast.Node) []*ast.Node {
	out := make([]*ast.Node, 0, len(nodes))
	for _, n := range nodes {
		if n != nil {
			out = append(out, n)
		}
	}
	return out
}
