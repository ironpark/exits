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
	KindMap          TypeKind = "map"
	KindSet          TypeKind = "set"
	KindBuiltin      TypeKind = "builtin"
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

// WellKnownBuiltins lists standard ECMAScript/Web built-in object types that
// DescribeType recognizes as KindBuiltin rather than expanding their prototype
// methods into Properties.
var WellKnownBuiltins = map[string]bool{
	"Date":              true,
	"RegExp":            true,
	"Error":             true,
	"URL":               true,
	"URLSearchParams":   true,
	"ArrayBuffer":       true,
	"SharedArrayBuffer": true,
	"DataView":          true,
	"Int8Array":         true,
	"Uint8Array":        true,
	"Uint8ClampedArray": true,
	"Int16Array":        true,
	"Uint16Array":       true,
	"Int32Array":        true,
	"Uint32Array":       true,
	"Float32Array":      true,
	"Float64Array":      true,
	"BigInt64Array":     true,
	"BigUint64Array":    true,
	"WeakMap":           true,
	"WeakSet":           true,
	"Function":          true,
}

// TupleElementInfo describes a single element in a tuple type, preserving
// TypeScript labeled tuple names, optionality (`?`), and rest markers (`...`).
type TupleElementInfo struct {
	Label    string
	Type     *TypeInfo
	Optional bool
	Rest     bool
}

// TypeInfo is a cycle-safe, normalized structural representation of a
// *checker.Type. RawType always preserves direct access to the compiler type.
type TypeInfo struct {
	ID                  checker.TypeId
	Kind                TypeKind
	Name                string             // Type alias, interface, class, or built-in name
	Text                string             // checker.TypeToString(t)
	Primitive           string             // Populated when Kind == KindPrimitive
	LiteralValue        any                // string | float64 | bool | string(bigint) when Kind == KindLiteral
	Readonly            bool               // True for ReadonlyArray, ReadonlyMap, ReadonlySet, readonly tuple
	Properties          []PropertyInfo     // Populated for Object / Interface / Class types
	Elements            []*TypeInfo        // Array/Set/Promise elem, Map [K,V], Tuple elems, Union/Intersection arms
	TupleElements       []TupleElementInfo // Detailed tuple element metadata (labels, optional, rest)
	TypeArguments       []*TypeInfo        // Generic type arguments on referenced or aliased types
	BaseTypes           []*TypeInfo        // Direct base classes / extended interfaces
	Signatures          []SignatureInfo    // Call signatures for Function / callable objects
	ConstructSignatures []SignatureInfo    // Constructor signatures (`new (...) => T`)
	IndexInfos          []IndexInfo        // Index signatures such as Record<string, T> or [k: string]: V
	IsRecursive         bool               // True when this node terminates a recursive cycle (Kind == KindRef)
	RawType             *checker.Type
}

// PropertyInfo describes a resolved property on an object, interface, or class type.
type PropertyInfo struct {
	Name        string
	Type        *TypeInfo
	Optional    bool
	Readonly    bool
	JSDoc       JSDocInfo
	Decorators  []DecoratorInfo
	Symbol      *ast.Symbol
	Declaration *ast.Node
}

// ParamInfo describes a single parameter in a call or construct signature.
type ParamInfo struct {
	Name       string
	Type       *TypeInfo
	Optional   bool
	Rest       bool
	JSDoc      string
	Decorators []DecoratorInfo
}

// SignatureInfo describes a resolved call or construct signature.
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
	maxDepth       int
	expandBuiltins bool
	customHook     func(t *checker.Type) (*TypeInfo, bool)
}

// WithMaxDepth limits recursion depth when describing deeply nested types (default: 32).
func WithMaxDepth(depth int) DescribeOption {
	return func(c *describeConfig) {
		if depth > 0 {
			c.maxDepth = depth
		}
	}
}

// WithExpandBuiltins forces DescribeType to expand built-in object types (such
// as Date or Map) into full KindObject property lists instead of emitting
// KindBuiltin / KindMap / KindSet.
func WithExpandBuiltins(expand bool) DescribeOption {
	return func(c *describeConfig) {
		c.expandBuiltins = expand
	}
}

// WithCustomTypeHook registers a hook called before default type classification.
// Returning (info, true) short-circuits default processing for that type.
func WithCustomTypeHook(fn func(t *checker.Type) (*TypeInfo, bool)) DescribeOption {
	return func(c *describeConfig) {
		c.customHook = fn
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
		in:             in,
		enclosing:      enclosing,
		maxDepth:       cfg.maxDepth,
		expandBuiltins: cfg.expandBuiltins,
		customHook:     cfg.customHook,
		active:         make(map[checker.TypeId]bool),
	}
	return ctx.describe(t, 0)
}

type describeCtx struct {
	in             *Inspector
	enclosing      *ast.Node
	maxDepth       int
	expandBuiltins bool
	customHook     func(t *checker.Type) (*TypeInfo, bool)
	active         map[checker.TypeId]bool
}

func (d *describeCtx) describe(t *checker.Type, depth int) *TypeInfo {
	if t == nil {
		return &TypeInfo{Kind: KindUnknown}
	}
	if d.customHook != nil {
		if custom, ok := d.customHook(t); ok {
			return custom
		}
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
		return &TypeInfo{
			ID:           id,
			Kind:         KindLiteral,
			Name:         name,
			Text:         text,
			LiteralValue: extractLiteralValue(t),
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

	// 7. Tuples (`[string, number]` and labeled tuples `[id: string, name?: string]`).
	if t.IsTupleType() {
		args := c.GetTypeArguments(t)
		elems := make([]*TypeInfo, 0, len(args))
		tupleElems := make([]TupleElementInfo, 0, len(args))

		var infos []checker.TupleElementInfo
		var readonly bool
		if tt := t.TargetTupleType(); tt != nil {
			infos = tt.ElementInfos()
			readonly = tt.IsReadonly()
		}

		for i, arg := range args {
			desc := d.describe(arg, depth+1)
			elems = append(elems, desc)
			te := TupleElementInfo{Type: desc}
			if i < len(infos) {
				ef := infos[i].TupleElementFlags()
				te.Optional = ef&checker.ElementFlagsOptional != 0
				te.Rest = ef&(checker.ElementFlagsRest|checker.ElementFlagsVariadic) != 0
				if decl := infos[i].LabeledDeclaration(); decl != nil && decl.Name() != nil {
					te.Label = decl.Name().Text()
				}
			}
			tupleElems = append(tupleElems, te)
		}
		return &TypeInfo{
			ID:            id,
			Kind:          KindTuple,
			Name:          name,
			Text:          text,
			Readonly:      readonly,
			Elements:      elems,
			TupleElements: tupleElems,
			RawType:       t,
		}
	}

	// 8. Arrays (`T[]` / `Array<T>` / `ReadonlyArray<T>`).
	readonlyArr := isReadonlyArrayType(t)
	if c.IsArrayType(t) || readonlyArr {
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
			Readonly: readonlyArr,
			Elements: elems,
			RawType:  t,
		}
	}

	// 9. Well-known ECMAScript/Web built-ins (Map, Set, Date, RegExp, TypedArrays, Error...).
	if !d.expandBuiltins {
		symName := symbolName(t)
		switch symName {
		case "Map", "ReadonlyMap":
			args := c.GetTypeArguments(t)
			elems := make([]*TypeInfo, 0, len(args))
			for _, arg := range args {
				elems = append(elems, d.describe(arg, depth+1))
			}
			return &TypeInfo{
				ID:            id,
				Kind:          KindMap,
				Name:          symName,
				Text:          text,
				Readonly:      symName == "ReadonlyMap",
				Elements:      elems,
				TypeArguments: elems,
				RawType:       t,
			}
		case "Set", "ReadonlySet":
			args := c.GetTypeArguments(t)
			elems := make([]*TypeInfo, 0, len(args))
			for _, arg := range args {
				elems = append(elems, d.describe(arg, depth+1))
			}
			return &TypeInfo{
				ID:            id,
				Kind:          KindSet,
				Name:          symName,
				Text:          text,
				Readonly:      symName == "ReadonlySet",
				Elements:      elems,
				TypeArguments: elems,
				RawType:       t,
			}
		default:
			if WellKnownBuiltins[symName] {
				return &TypeInfo{
					ID:            id,
					Kind:          KindBuiltin,
					Name:          symName,
					Text:          text,
					TypeArguments: d.describeTypeArgs(t, depth+1),
					RawType:       t,
				}
			}
		}
	}

	// 10. Call/Construct signatures & Objects / Interfaces / Classes / Records.
	sigs := c.GetSignaturesOfType(t, checker.SignatureKindCall)
	ctors := c.GetSignaturesOfType(t, checker.SignatureKindConstruct)
	props := c.GetPropertiesOfType(t)
	idxInfos := c.GetIndexInfosOfType(t)

	sigInfos := make([]SignatureInfo, 0, len(sigs))
	for _, sig := range sigs {
		sigInfos = append(sigInfos, d.describeSignature(sig, depth+1))
	}
	ctorInfos := make([]SignatureInfo, 0, len(ctors))
	for _, sig := range ctors {
		ctorInfos = append(ctorInfos, d.describeSignature(sig, depth+1))
	}

	if len(sigs) > 0 && len(ctors) == 0 && len(props) == 0 && len(idxInfos) == 0 {
		return &TypeInfo{
			ID:         id,
			Kind:       KindFunction,
			Name:       name,
			Text:       text,
			Signatures: sigInfos,
			RawType:    t,
		}
	}

	if flags&checker.TypeFlagsObject != 0 || len(props) > 0 || len(idxInfos) > 0 || len(ctors) > 0 {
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
			var decs []DecoratorInfo
			if propDecl != nil {
				doc = JSDocOf(propDecl)
				decs = DecoratorsOf(propDecl)
			}
			propInfos = append(propInfos, PropertyInfo{
				Name:        propSym.Name(),
				Type:        d.describe(propType, depth+1),
				Optional:    propSym.Flags()&ast.SymbolFlagsOptional != 0,
				Readonly:    c.IsReadonlySymbol(propSym),
				JSDoc:       doc,
				Decorators:  decs,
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

		var baseTypes []*TypeInfo
		if t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
			for _, bt := range c.GetBaseTypes(t) {
				baseTypes = append(baseTypes, d.describe(bt, depth+1))
			}
		} else if target := t.Target(); target != nil && target.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
			for _, bt := range c.GetBaseTypes(target) {
				baseTypes = append(baseTypes, d.describe(bt, depth+1))
			}
		}

		return &TypeInfo{
			ID:                  id,
			Kind:                KindObject,
			Name:                name,
			Text:                text,
			Properties:          propInfos,
			TypeArguments:       d.describeTypeArgs(t, depth+1),
			BaseTypes:           baseTypes,
			Signatures:          sigInfos,
			ConstructSignatures: ctorInfos,
			IndexInfos:          indexList,
			RawType:             t,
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

func (d *describeCtx) describeTypeArgs(t *checker.Type, depth int) []*TypeInfo {
	var raw []*checker.Type
	if alias := t.Alias(); alias != nil && len(alias.TypeArguments()) > 0 {
		raw = alias.TypeArguments()
	} else if t.ObjectFlags()&checker.ObjectFlagsReference != 0 {
		raw = d.in.checker.GetTypeArguments(t)
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]*TypeInfo, 0, len(raw))
	for _, arg := range raw {
		out = append(out, d.describe(arg, depth))
	}
	return out
}

func (d *describeCtx) describeSignature(sig *checker.Signature, depth int) SignatureInfo {
	c := d.in.checker
	var doc JSDocInfo
	if decl := sig.Declaration(); decl != nil {
		doc = JSDocOf(decl)
	}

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
		var decs []DecoratorInfo
		if pDecl != nil {
			decs = DecoratorsOf(pDecl)
		}
		params = append(params, ParamInfo{
			Name:       pSym.Name(),
			Type:       d.describe(pType, depth+1),
			Optional:   isOpt,
			Rest:       isRest,
			JSDoc:      doc.ParamDoc(pSym.Name()),
			Decorators: decs,
		})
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

func symbolName(t *checker.Type) string {
	if sym := t.Symbol(); sym != nil {
		return sym.Name()
	}
	return ""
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
	return symbolName(t) == "ReadonlyArray"
}
