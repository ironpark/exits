package tsgen

import (
	"encoding"
	"encoding/json"
	gotypes "go/types"
	"reflect"
	"strings"
	"time"
	"unicode"

	"github.com/ironpark/exits/ts/ast"
)

var (
	timeType          = reflect.TypeOf(time.Time{})
	jsonRawMsgType    = reflect.TypeOf(json.RawMessage{})
	textMarshalerType = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
)

// GoMapper converts Go reflect.Type or go/types.Type definitions into
// TypeScript AST interfaces and type nodes on a FileBuilder.
type GoMapper struct {
	structTag         string
	exported          bool
	pointersNullable  bool
	omitemptyOptional bool
	customReflect     map[reflect.Type]func(*FileBuilder) *ast.TypeNode
	customNamed       map[string]func(*FileBuilder) *ast.TypeNode
	typeDocResolver   func(typeName string) string
	fieldDocResolver  func(typeName, fieldName string) string

	emittedReflect map[reflect.Type]string
	usedNames      map[string]reflect.Type
	emittedGoTypes map[string]string
}

// GoMapperOption configures NewGoMapper.
type GoMapperOption func(*GoMapper)

// WithStructTag sets the struct tag name used to derive TypeScript property
// names, omitempty optionality, and `,string` encoding (default: "json").
func WithStructTag(tag string) GoMapperOption {
	return func(m *GoMapper) { m.structTag = tag }
}

// WithExported controls whether generated top-level interfaces are exported (default: true).
func WithExported(exported bool) GoMapperOption {
	return func(m *GoMapper) { m.exported = exported }
}

// WithPointersNullable controls whether pointer fields emit `T | null` (default: true).
func WithPointersNullable(nullable bool) GoMapperOption {
	return func(m *GoMapper) { m.pointersNullable = nullable }
}

// WithCustomReflectType overrides the TypeScript type generated for a specific reflect.Type.
func WithCustomReflectType(t reflect.Type, fn func(*FileBuilder) *ast.TypeNode) GoMapperOption {
	return func(m *GoMapper) { m.customReflect[t] = fn }
}

// WithCustomNamedType overrides the TypeScript type generated for a fully qualified
// go/types named type (e.g. "time.Time" or "github.com/google/uuid.UUID").
func WithCustomNamedType(fullName string, fn func(*FileBuilder) *ast.TypeNode) GoMapperOption {
	return func(m *GoMapper) { m.customNamed[fullName] = fn }
}

// WithTypeDocResolver supplies JSDoc comments for generated interfaces (useful
// when pairing AddGoType with Go AST doc comments).
func WithTypeDocResolver(fn func(typeName string) string) GoMapperOption {
	return func(m *GoMapper) { m.typeDocResolver = fn }
}

// WithFieldDocResolver supplies JSDoc comments for generated interface properties.
func WithFieldDocResolver(fn func(typeName, fieldName string) string) GoMapperOption {
	return func(m *GoMapper) { m.fieldDocResolver = fn }
}

// NewGoMapper creates a Go-to-TypeScript mapper with sensible JSON/REST defaults.
func NewGoMapper(opts ...GoMapperOption) *GoMapper {
	m := &GoMapper{
		structTag:         "json",
		exported:          true,
		pointersNullable:  true,
		omitemptyOptional: true,
		customReflect: map[reflect.Type]func(*FileBuilder) *ast.TypeNode{
			timeType:       func(b *FileBuilder) *ast.TypeNode { return b.String() },
			jsonRawMsgType: func(b *FileBuilder) *ast.TypeNode { return b.Unknown() },
		},
		customNamed: map[string]func(*FileBuilder) *ast.TypeNode{
			"time.Time":                func(b *FileBuilder) *ast.TypeNode { return b.String() },
			"encoding/json.RawMessage": func(b *FileBuilder) *ast.TypeNode { return b.Unknown() },
		},
		emittedReflect: make(map[reflect.Type]string),
		usedNames:      make(map[string]reflect.Type),
		emittedGoTypes: make(map[string]string),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// AddType converts a Go value (or reflect.Type) into a TypeScript TypeNode,
// emitting any referenced named structs as top-level interfaces on b.
func (m *GoMapper) AddType(b *FileBuilder, v any) *ast.TypeNode {
	if v == nil {
		return b.Unknown()
	}
	if rt, ok := v.(reflect.Type); ok {
		return m.mapReflectType(b, rt)
	}
	return m.mapReflectType(b, reflect.TypeOf(v))
}

func (m *GoMapper) mapReflectType(b *FileBuilder, t reflect.Type) *ast.TypeNode {
	if t == nil {
		return b.Unknown()
	}
	if custom, ok := m.customReflect[t]; ok {
		return custom(b)
	}

	switch t.Kind() {
	case reflect.Pointer:
		inner := m.mapReflectType(b, t.Elem())
		if m.pointersNullable {
			return b.Nullable(inner)
		}
		return inner
	case reflect.Bool:
		return b.Boolean()
	case reflect.String:
		return b.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return b.Number()
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			// []byte marshals as base64 string in encoding/json (json.RawMessage is handled above).
			return b.String()
		}
		return b.Array(m.mapReflectType(b, t.Elem()))
	case reflect.Array:
		if implementsTextMarshaler(t) {
			return b.String()
		}
		return b.Array(m.mapReflectType(b, t.Elem()))
	case reflect.Map:
		key := m.mapReflectType(b, t.Key())
		val := m.mapReflectType(b, t.Elem())
		return b.Record(key, val)
	case reflect.Interface:
		return b.Unknown()
	case reflect.Struct:
		if implementsTextMarshaler(t) {
			return b.String()
		}
		return m.mapReflectStruct(b, t)
	default:
		return b.Unknown()
	}
}

func implementsTextMarshaler(t reflect.Type) bool {
	if t.Implements(textMarshalerType) {
		return true
	}
	if t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(textMarshalerType) {
		return true
	}
	return false
}

func (m *GoMapper) mapReflectStruct(b *FileBuilder, t reflect.Type) *ast.TypeNode {
	if name := t.Name(); name != "" {
		if existing, ok := m.emittedReflect[t]; ok {
			return b.Ref(existing)
		}
		cleanName := m.allocateReflectName(t, name)
		// Register before recursing to support self-referential structs cleanly.
		m.emittedReflect[t] = cleanName

		var opts []DeclOption
		if m.exported {
			opts = append(opts, Export())
		}
		if m.typeDocResolver != nil {
			if doc := m.typeDocResolver(cleanName); doc != "" {
				opts = append(opts, JSDoc(doc))
			}
		}
		b.AddInterface(cleanName, func(ib *InterfaceBuilder) {
			m.addReflectStructFields(b, ib, cleanName, t)
		}, opts...)
		return b.Ref(cleanName)
	}

	return b.ObjectLiteral(func(ib *InterfaceBuilder) {
		m.addReflectStructFields(b, ib, "", t)
	})
}

func (m *GoMapper) allocateReflectName(t reflect.Type, rawName string) string {
	base := mangleGoGenericName(rawName)
	if prev, taken := m.usedNames[base]; !taken || prev == t {
		m.usedNames[base] = t
		return base
	}
	// Disambiguate colliding names across packages by prefixing package name.
	if pkg := t.PkgPath(); pkg != "" {
		parts := strings.Split(pkg, "/")
		cand := sanitizeIdent(parts[len(parts)-1]) + "_" + base
		if prev, taken := m.usedNames[cand]; !taken || prev == t {
			m.usedNames[cand] = t
			return cand
		}
	}
	m.usedNames[base] = t
	return base
}

func (m *GoMapper) addReflectStructFields(b *FileBuilder, ib *InterfaceBuilder, ownerName string, t reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := parseStructTag(f.Name, f.Tag.Get(m.structTag))
		if tag.skip {
			continue
		}
		// Flatten anonymous embedded structs when no explicit JSON field name is given.
		if f.Anonymous && f.Tag.Get(m.structTag) == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != timeType && !implementsTextMarshaler(ft) {
				m.addReflectStructFields(b, ib, ownerName, ft)
				continue
			}
		}

		var propOpts []PropOption
		if tag.omitempty && m.omitemptyOptional {
			propOpts = append(propOpts, Optional())
		}
		if m.fieldDocResolver != nil && ownerName != "" {
			if doc := m.fieldDocResolver(ownerName, f.Name); doc != "" {
				propOpts = append(propOpts, PropJSDoc(doc))
			}
		}

		var tsType *ast.TypeNode
		if tag.asString {
			tsType = m.stringEncodedReflectType(b, f.Type)
		} else {
			tsType = m.mapReflectType(b, f.Type)
		}
		ib.Property(tag.name, tsType, propOpts...)
	}
}

func (m *GoMapper) stringEncodedReflectType(b *FileBuilder, t reflect.Type) *ast.TypeNode {
	if t.Kind() == reflect.Pointer {
		if m.pointersNullable {
			return b.Nullable(b.String())
		}
		return b.String()
	}
	return b.String()
}

// AddGoType converts a go/types.Type (from static Go analysis via go/packages)
// into a TypeScript TypeNode, emitting named (including generic!) struct
// definitions on b.
func (m *GoMapper) AddGoType(b *FileBuilder, t gotypes.Type) *ast.TypeNode {
	if t == nil {
		return b.Unknown()
	}
	switch x := t.(type) {
	case *gotypes.Alias:
		return m.AddGoType(b, gotypes.Unalias(x))
	case *gotypes.TypeParam:
		return b.Ref(x.Obj().Name())
	case *gotypes.Basic:
		switch {
		case x.Info()&gotypes.IsBoolean != 0:
			return b.Boolean()
		case x.Info()&gotypes.IsString != 0:
			return b.String()
		case x.Info()&(gotypes.IsInteger|gotypes.IsFloat) != 0:
			return b.Number()
		default:
			return b.Unknown()
		}
	case *gotypes.Pointer:
		inner := m.AddGoType(b, x.Elem())
		if m.pointersNullable {
			return b.Nullable(inner)
		}
		return inner
	case *gotypes.Slice:
		if basic, ok := x.Elem().(*gotypes.Basic); ok && basic.Kind() == gotypes.Byte {
			return b.String()
		}
		return b.Array(m.AddGoType(b, x.Elem()))
	case *gotypes.Array:
		return b.Array(m.AddGoType(b, x.Elem()))
	case *gotypes.Map:
		return b.Record(m.AddGoType(b, x.Key()), m.AddGoType(b, x.Elem()))
	case *gotypes.Interface:
		return b.Unknown()
	case *gotypes.Named:
		fullName := qualifiedGoTypesName(x.Obj())
		if custom, ok := m.customNamed[fullName]; ok {
			return custom(b)
		}
		origin := x.Origin()
		if st, ok := origin.Underlying().(*gotypes.Struct); ok {
			tsName := sanitizeIdent(origin.Obj().Name())
			if _, emitted := m.emittedGoTypes[fullName]; !emitted {
				m.emittedGoTypes[fullName] = tsName

				var opts []DeclOption
				if m.exported {
					opts = append(opts, Export())
				}
				if m.typeDocResolver != nil {
					if doc := m.typeDocResolver(tsName); doc != "" {
						opts = append(opts, JSDoc(doc))
					}
				}
				// Emit generic type parameters on the TypeScript interface when origin is generic!
				if tparams := origin.TypeParams(); tparams != nil && tparams.Len() > 0 {
					specs := make([]TypeParamSpec, 0, tparams.Len())
					for i := 0; i < tparams.Len(); i++ {
						specs = append(specs, TypeParamSpec{Name: tparams.At(i).Obj().Name()})
					}
					opts = append(opts, WithTypeParams(specs...))
				}
				b.AddInterface(tsName, func(ib *InterfaceBuilder) {
					m.addGoTypesStructFields(b, ib, tsName, st)
				}, opts...)
			}
			// If x is an instantiated generic (e.g. Page[User]), emit Page<User>.
			if targs := x.TypeArgs(); targs != nil && targs.Len() > 0 {
				tsArgs := make([]*ast.TypeNode, 0, targs.Len())
				for i := 0; i < targs.Len(); i++ {
					tsArgs = append(tsArgs, m.AddGoType(b, targs.At(i)))
				}
				return b.Ref(tsName, tsArgs...)
			}
			return b.Ref(tsName)
		}
		return m.AddGoType(b, x.Underlying())
	case *gotypes.Struct:
		return b.ObjectLiteral(func(ib *InterfaceBuilder) {
			m.addGoTypesStructFields(b, ib, "", x)
		})
	default:
		return b.Unknown()
	}
}

func (m *GoMapper) addGoTypesStructFields(b *FileBuilder, ib *InterfaceBuilder, ownerName string, st *gotypes.Struct) {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if !f.Exported() {
			continue
		}
		rawTag := reflect.StructTag(st.Tag(i)).Get(m.structTag)
		tag := parseStructTag(f.Name(), rawTag)
		if tag.skip {
			continue
		}
		if f.Embedded() && rawTag == "" {
			ft := f.Type()
			if ptr, ok := ft.(*gotypes.Pointer); ok {
				ft = ptr.Elem()
			}
			if underlying, ok := ft.Underlying().(*gotypes.Struct); ok {
				m.addGoTypesStructFields(b, ib, ownerName, underlying)
				continue
			}
		}
		var propOpts []PropOption
		if tag.omitempty && m.omitemptyOptional {
			propOpts = append(propOpts, Optional())
		}
		if m.fieldDocResolver != nil && ownerName != "" {
			if doc := m.fieldDocResolver(ownerName, f.Name()); doc != "" {
				propOpts = append(propOpts, PropJSDoc(doc))
			}
		}

		var tsType *ast.TypeNode
		if tag.asString {
			if _, isPtr := f.Type().(*gotypes.Pointer); isPtr && m.pointersNullable {
				tsType = b.Nullable(b.String())
			} else {
				tsType = b.String()
			}
		} else {
			tsType = m.AddGoType(b, f.Type())
		}
		ib.Property(tag.name, tsType, propOpts...)
	}
}

type parsedStructTag struct {
	name      string
	omitempty bool
	asString  bool
	skip      bool
}

func parseStructTag(fieldName, tag string) parsedStructTag {
	if tag == "-" {
		return parsedStructTag{skip: true}
	}
	if tag == "" {
		return parsedStructTag{name: fieldName}
	}
	parts := strings.Split(tag, ",")
	res := parsedStructTag{name: fieldName}
	if parts[0] != "" {
		res.name = parts[0]
	}
	for _, opt := range parts[1:] {
		switch opt {
		case "omitempty", "omitzero":
			res.omitempty = true
		case "string":
			res.asString = true
		}
	}
	return res
}

// mangleGoGenericName converts reflect generic names like
// "Page[github.com/foo/bar.User]" into collision-free TypeScript identifiers
// like "Page_User".
func mangleGoGenericName(name string) string {
	idx := strings.IndexByte(name, '[')
	if idx < 0 {
		return sanitizeIdent(name)
	}
	base := sanitizeIdent(name[:idx])
	inner := strings.TrimSuffix(name[idx+1:], "]")
	args := splitTopLevelComma(inner)
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, base)
	for _, arg := range args {
		arg = strings.TrimSpace(arg)
		// Drop pointer/slice prefixes cleanly.
		arg = strings.TrimLeft(arg, "*")
		if strings.HasPrefix(arg, "[]") {
			arg = mangleGoGenericName(strings.TrimPrefix(arg, "[]")) + "List"
		} else {
			if nestedIdx := strings.IndexByte(arg, '['); nestedIdx >= 0 {
				arg = mangleGoGenericName(arg)
			} else {
				if dot := strings.LastIndexByte(arg, '.'); dot >= 0 {
					arg = arg[dot+1:]
				}
				arg = sanitizeIdent(arg)
			}
		}
		if arg != "" {
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, "_")
}

func splitTopLevelComma(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func sanitizeIdent(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' {
			sb.WriteRune(r)
		}
	}
	if sb.Len() == 0 {
		return "Type"
	}
	return sb.String()
}

func qualifiedGoTypesName(obj *gotypes.TypeName) string {
	if obj.Pkg() == nil {
		return obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}
