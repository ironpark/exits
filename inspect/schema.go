package inspect

import (
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/checker"
	"github.com/ironpark/exits/ts/jsnum"
)

// TypeKind categorizes a resolved TypeScript semantic type into a small set of
// structural kinds suitable for JSON Schema, OpenAPI, or cross-language codegen.
type TypeKind string

const (
	KindPrimitive    TypeKind = "primitive"
	KindLiteral      TypeKind = "literal"
	KindArray        TypeKind = "array"
	KindTuple        TypeKind = "tuple"
	KindObject       TypeKind = "object"
	KindUnion        TypeKind = "union"
	KindIntersection TypeKind = "intersection"
	KindFunction     TypeKind = "function"
	KindEnum         TypeKind = "enum"
	KindPromise      TypeKind = "promise"
	KindTypeParam    TypeKind = "typeParam"
	KindRef          TypeKind = "ref"
	KindUnknown      TypeKind = "unknown"
)

// TypeInfo is a cycle-safe, normalized structural representation of a
// *checker.Type. RawType always preserves direct access to the compiler type.
type TypeInfo struct {
	ID           checker.TypeId
	Kind         TypeKind
	Name         string          // Type alias or symbol name, when named
	Text         string          // checker.TypeToString(t)
	Primitive    string          // Populated when Kind == KindPrimitive
	LiteralValue any             // string | float64 | bool | string(bigint) when Kind == KindLiteral
	Properties   []PropertyInfo  // Populated for Object / Interface types
	Elements     []*TypeInfo     // Array elem (len 1), Promise inner (len 1), Tuple elems, Union/Intersection arms
	Signatures   []SignatureInfo // Call signatures for Function / callable objects
	IndexInfos   []IndexInfo     // Index signatures such as Record<string, T> or [k: string]: V
	IsRecursive  bool            // True when this node terminates a recursive cycle (Kind == KindRef)
	RawType      *checker.Type
}

// PropertyInfo describes a resolved property on an object or interface type.
type PropertyInfo struct {
	Name        string
	Type        *TypeInfo
	Optional    bool
	Readonly    bool
	JSDoc       JSDocInfo
	Symbol      *ast.Symbol
	Declaration *ast.Node
}

// ParamInfo describes a single parameter in a call signature.
type ParamInfo struct {
	Name     string
	Type     *TypeInfo
	Optional bool
	Rest     bool
}

// SignatureInfo describes a resolved call signature.
type SignatureInfo struct {
	Parameters []ParamInfo
	ReturnType *TypeInfo
	JSDoc      JSDocInfo
}

// IndexInfo describes an index signature (`[key: KeyType]: ValueType`).
type IndexInfo struct {
	KeyType   *TypeInfo
	ValueType *TypeInfo
	Readonly  bool
}

// DescribeOption configures DescribeType.
type DescribeOption func(*describeConfig)

type describeConfig struct {
	maxDepth int
}

// WithMaxDepth limits recursion depth when describing deeply nested types (default: 32).
func WithMaxDepth(depth int) DescribeOption {
	return func(c *describeConfig) {
		if depth > 0 {
			c.maxDepth = depth
		}
	}
}

// DescribeType walks a *checker.Type and produces a cycle-safe TypeInfo graph
// ready for schema or code generation.
func (in *Inspector) DescribeType(t *checker.Type, enclosing *ast.Node, opts ...DescribeOption) *TypeInfo {
	cfg := describeConfig{maxDepth: 32}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	ctx := &describeCtx{
		in:        in,
		enclosing: enclosing,
		maxDepth:  cfg.maxDepth,
		active:    make(map[checker.TypeId]bool),
	}
	return ctx.describe(t, 0)
}

type describeCtx struct {
	in        *Inspector
	enclosing *ast.Node
	maxDepth  int
	active    map[checker.TypeId]bool
}

func (d *describeCtx) describe(t *checker.Type, depth int) *TypeInfo {
	if t == nil {
		return &TypeInfo{Kind: KindUnknown}
	}
	c := d.in.checker
	id := t.Id()
	name := typeDisplayName(t)
	text := c.TypeToString(t)

	// Guard against recursive cycles and excessive depth.
	if d.active[id] || depth >= d.maxDepth {
		return &TypeInfo{
			ID:          id,
			Kind:        KindRef,
			Name:        name,
			Text:        text,
			IsRecursive: d.active[id],
			RawType:     t,
		}
	}

	flags := t.Flags()

	// 1. Primitives & Intrinsic keywords (check Boolean BEFORE Union, because TS models boolean as true | false).
	if prim, ok := primitiveName(flags); ok {
		return &TypeInfo{
			ID:        id,
			Kind:      KindPrimitive,
			Name:      name,
			Text:      text,
			Primitive: prim,
			RawType:   t,
		}
	}

	// 2. Literal types (string, number, boolean, bigint).
	if flags&checker.TypeFlagsLiteral != 0 {
		val := extractLiteralValue(t)
		kind := KindLiteral
		if flags&checker.TypeFlagsEnumLiteral != 0 && t.Symbol() != nil {
			kind = KindLiteral
		}
		return &TypeInfo{
			ID:           id,
			Kind:         kind,
			Name:         name,
			Text:         text,
			LiteralValue: val,
			RawType:      t,
		}
	}

	// 3. Type parameters (e.g. generic `T`).
	if flags&checker.TypeFlagsTypeParameter != 0 {
		return &TypeInfo{
			ID:      id,
			Kind:    KindTypeParam,
			Name:    name,
			Text:    text,
			RawType: t,
		}
	}

	// Mark active before recursing into composite types.
	d.active[id] = true
	defer delete(d.active, id)

	// 4. Enum unions (`enum Role { Admin = "admin", Member = "member" }`).
	if flags&checker.TypeFlagsEnumLike != 0 && t.IsUnion() {
		arms := t.Types()
		elems := make([]*TypeInfo, 0, len(arms))
		for _, arm := range arms {
			elems = append(elems, d.describe(arm, depth+1))
		}
		return &TypeInfo{
			ID:       id,
			Kind:     KindEnum,
			Name:     name,
			Text:     text,
			Elements: elems,
			RawType:  t,
		}
	}

	// 5. Unions & Intersections.
	if t.IsUnion() {
		arms := t.Types()
		elems := make([]*TypeInfo, 0, len(arms))
		for _, arm := range arms {
			elems = append(elems, d.describe(arm, depth+1))
		}
		return &TypeInfo{
			ID:       id,
			Kind:     KindUnion,
			Name:     name,
			Text:     text,
			Elements: elems,
			RawType:  t,
		}
	}
	if t.IsIntersection() {
		arms := t.Types()
		elems := make([]*TypeInfo, 0, len(arms))
		for _, arm := range arms {
			elems = append(elems, d.describe(arm, depth+1))
		}
		return &TypeInfo{
			ID:       id,
			Kind:     KindIntersection,
			Name:     name,
			Text:     text,
			Elements: elems,
			RawType:  t,
		}
	}

	// 6. Promise<T>.
	if promised := c.GetPromisedTypeOfPromise(t); promised != nil && promised != t {
		return &TypeInfo{
			ID:       id,
			Kind:     KindPromise,
			Name:     name,
			Text:     text,
			Elements: []*TypeInfo{d.describe(promised, depth+1)},
			RawType:  t,
		}
	}

	// 7. Tuples (`[string, number]`).
	if t.IsTupleType() {
		args := c.GetTypeArguments(t)
		elems := make([]*TypeInfo, 0, len(args))
		for _, arg := range args {
			elems = append(elems, d.describe(arg, depth+1))
		}
		return &TypeInfo{
			ID:       id,
			Kind:     KindTuple,
			Name:     name,
			Text:     text,
			Elements: elems,
			RawType:  t,
		}
	}

	// 8. Arrays (`T[]` / `Array<T>` / `ReadonlyArray<T>`).
	if c.IsArrayType(t) || isReadonlyArrayType(t) {
		elemType := c.GetElementTypeOfArrayType(t)
		if elemType == nil {
			if args := c.GetTypeArguments(t); len(args) == 1 {
				elemType = args[0]
			}
		}
		var elems []*TypeInfo
		if elemType != nil {
			elems = []*TypeInfo{d.describe(elemType, depth+1)}
		}
		return &TypeInfo{
			ID:       id,
			Kind:     KindArray,
			Name:     name,
			Text:     text,
			Elements: elems,
			RawType:  t,
		}
	}

	// 9. Call signatures & Objects / Interfaces / Records.
	sigs := c.GetSignaturesOfType(t, checker.SignatureKindCall)
	props := c.GetPropertiesOfType(t)
	idxInfos := c.GetIndexInfosOfType(t)

	sigInfos := make([]SignatureInfo, 0, len(sigs))
	for _, sig := range sigs {
		sigInfos = append(sigInfos, d.describeSignature(sig, depth+1))
	}

	if len(sigs) > 0 && len(props) == 0 && len(idxInfos) == 0 {
		return &TypeInfo{
			ID:         id,
			Kind:       KindFunction,
			Name:       name,
			Text:       text,
			Signatures: sigInfos,
			RawType:    t,
		}
	}

	if flags&checker.TypeFlagsObject != 0 || len(props) > 0 || len(idxInfos) > 0 {
		propInfos := make([]PropertyInfo, 0, len(props))
		for _, propSym := range props {
			propDecl := primaryDeclaration(propSym)
			var propType *checker.Type
			if d.enclosing != nil {
				propType = c.GetTypeOfSymbolAtLocation(propSym, d.enclosing)
			} else if propDecl != nil {
				propType = c.GetTypeOfSymbolAtLocation(propSym, propDecl)
			} else {
				propType = c.GetTypeOfSymbol(propSym)
			}
			var doc JSDocInfo
			if propDecl != nil {
				doc = JSDocOf(propDecl)
			}
			propInfos = append(propInfos, PropertyInfo{
				Name:        propSym.Name(),
				Type:        d.describe(propType, depth+1),
				Optional:    propSym.Flags()&ast.SymbolFlagsOptional != 0,
				Readonly:    c.IsReadonlySymbol(propSym),
				JSDoc:       doc,
				Symbol:      propSym,
				Declaration: propDecl,
			})
		}

		indexList := make([]IndexInfo, 0, len(idxInfos))
		for _, idx := range idxInfos {
			indexList = append(indexList, IndexInfo{
				KeyType:   d.describe(idx.KeyType(), depth+1),
				ValueType: d.describe(idx.ValueType(), depth+1),
				Readonly:  idx.IsReadonly(),
			})
		}

		return &TypeInfo{
			ID:         id,
			Kind:       KindObject,
			Name:       name,
			Text:       text,
			Properties: propInfos,
			Signatures: sigInfos,
			IndexInfos: indexList,
			RawType:    t,
		}
	}

	return &TypeInfo{
		ID:      id,
		Kind:    KindUnknown,
		Name:    name,
		Text:    text,
		RawType: t,
	}
}

func (d *describeCtx) describeSignature(sig *checker.Signature, depth int) SignatureInfo {
	c := d.in.checker
	rawParams := sig.Parameters()
	params := make([]ParamInfo, 0, len(rawParams))
	for i, pSym := range rawParams {
		pDecl := primaryDeclaration(pSym)
		var pType *checker.Type
		if pDecl != nil {
			pType = c.GetTypeOfSymbolAtLocation(pSym, pDecl)
		} else {
			pType = c.GetTypeOfSymbol(pSym)
		}
		isOpt := pSym.Flags()&ast.SymbolFlagsOptional != 0
		if !isOpt && pDecl != nil && pDecl.Kind == ast.KindParameter {
			isOpt = c.IsOptionalParameter(pDecl)
		}
		isRest := sig.HasRestParameter() && i == len(rawParams)-1
		params = append(params, ParamInfo{
			Name:     pSym.Name(),
			Type:     d.describe(pType, depth+1),
			Optional: isOpt,
			Rest:     isRest,
		})
	}
	var doc JSDocInfo
	if decl := sig.Declaration(); decl != nil {
		doc = JSDocOf(decl)
	}
	return SignatureInfo{
		Parameters: params,
		ReturnType: d.describe(c.GetReturnTypeOfSignature(sig), depth+1),
		JSDoc:      doc,
	}
}

func primitiveName(flags checker.TypeFlags) (string, bool) {
	switch {
	case flags&checker.TypeFlagsString != 0:
		return "string", true
	case flags&checker.TypeFlagsNumber != 0:
		return "number", true
	case flags&checker.TypeFlagsBoolean != 0:
		return "boolean", true
	case flags&checker.TypeFlagsBigInt != 0:
		return "bigint", true
	case flags&checker.TypeFlagsESSymbol != 0:
		return "symbol", true
	case flags&checker.TypeFlagsVoid != 0:
		return "void", true
	case flags&checker.TypeFlagsUndefined != 0:
		return "undefined", true
	case flags&checker.TypeFlagsNull != 0:
		return "null", true
	case flags&checker.TypeFlagsAny != 0:
		return "any", true
	case flags&checker.TypeFlagsUnknown != 0:
		return "unknown", true
	case flags&checker.TypeFlagsNever != 0:
		return "never", true
	case flags&checker.TypeFlagsNonPrimitive != 0:
		return "object", true
	default:
		return "", false
	}
}

func extractLiteralValue(t *checker.Type) any {
	lit := t.AsLiteralType()
	if lit == nil {
		return nil
	}
	v := lit.Value()
	switch x := v.(type) {
	case jsnum.Number:
		return float64(x)
	case jsnum.PseudoBigInt:
		return x.String()
	default:
		return v
	}
}

func typeDisplayName(t *checker.Type) string {
	if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
		return alias.Symbol().Name()
	}
	if sym := t.Symbol(); sym != nil {
		n := sym.Name()
		if n != "__type" && n != "__object" && n != "__function" {
			return n
		}
	}
	return ""
}

func isReadonlyArrayType(t *checker.Type) bool {
	if sym := t.Symbol(); sym != nil && sym.Name() == "ReadonlyArray" {
		return true
	}
	return false
}
