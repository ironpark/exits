package tsgen

import (
	gotypes "go/types"
	"reflect"
	"strings"
	"time"

	"github.com/ironpark/exits/ts/ast"
)

var timeType = reflect.TypeOf(time.Time{})

// GoMapper converts Go reflect.Type or go/types.Type definitions into
// TypeScript AST interfaces and type nodes on a FileBuilder.
type GoMapper struct {
	structTag         string
	exported          bool
	pointersNullable  bool
	omitemptyOptional bool
	customReflect     map[reflect.Type]func(*FileBuilder) *ast.TypeNode
	customNamed       map[string]func(*FileBuilder) *ast.TypeNode

	emittedReflect map[reflect.Type]string
	emittedGoTypes map[string]bool
}

// GoMapperOption configures NewGoMapper.
type GoMapperOption func(*GoMapper)

// WithStructTag sets the struct tag name used to derive TypeScript property
// names and omitempty optionality (default: "json").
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

// NewGoMapper creates a Go-to-TypeScript mapper with sensible JSON/REST defaults.
func NewGoMapper(opts ...GoMapperOption) *GoMapper {
	m := &GoMapper{
		structTag:         "json",
		exported:          true,
		pointersNullable:  true,
		omitemptyOptional: true,
		customReflect: map[reflect.Type]func(*FileBuilder) *ast.TypeNode{
			timeType: func(b *FileBuilder) *ast.TypeNode { return b.String() },
		},
		customNamed: map[string]func(*FileBuilder) *ast.TypeNode{
			"time.Time": func(b *FileBuilder) *ast.TypeNode { return b.String() },
		},
		emittedReflect: make(map[reflect.Type]string),
		emittedGoTypes: make(map[string]bool),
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
			// []byte marshals as base64 string in encoding/json.
			return b.String()
		}
		return b.Array(m.mapReflectType(b, t.Elem()))
	case reflect.Array:
		return b.Array(m.mapReflectType(b, t.Elem()))
	case reflect.Map:
		key := m.mapReflectType(b, t.Key())
		val := m.mapReflectType(b, t.Elem())
		return b.Record(key, val)
	case reflect.Interface:
		return b.Unknown()
	case reflect.Struct:
		return m.mapReflectStruct(b, t)
	default:
		return b.Unknown()
	}
}

func (m *GoMapper) mapReflectStruct(b *FileBuilder, t reflect.Type) *ast.TypeNode {
	if name := t.Name(); name != "" {
		cleanName := sanitizeGoTypeName(name)
		if existing, ok := m.emittedReflect[t]; ok {
			return b.Ref(existing)
		}
		// Register before recursing to support self-referential structs cleanly.
		m.emittedReflect[t] = cleanName

		var opts []DeclOption
		if m.exported {
			opts = append(opts, Export())
		}
		b.AddInterface(cleanName, func(ib *InterfaceBuilder) {
			m.addReflectStructFields(b, ib, t)
		}, opts...)
		return b.Ref(cleanName)
	}

	return b.ObjectLiteral(func(ib *InterfaceBuilder) {
		m.addReflectStructFields(b, ib, t)
	})
}

func (m *GoMapper) addReflectStructFields(b *FileBuilder, ib *InterfaceBuilder, t reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, omitempty, skip := parseStructTag(f.Name, f.Tag.Get(m.structTag))
		if skip {
			continue
		}
		// Flatten anonymous embedded structs when no explicit JSON field name is given.
		if f.Anonymous && f.Tag.Get(m.structTag) == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != timeType {
				m.addReflectStructFields(b, ib, ft)
				continue
			}
		}

		var propOpts []PropOption
		if omitempty && m.omitemptyOptional {
			propOpts = append(propOpts, Optional())
		}
		tsType := m.mapReflectType(b, f.Type)
		ib.Property(name, tsType, propOpts...)
	}
}

// AddGoType converts a go/types.Type (from static Go analysis via go/packages)
// into a TypeScript TypeNode, emitting named struct definitions on b.
func (m *GoMapper) AddGoType(b *FileBuilder, t gotypes.Type) *ast.TypeNode {
	if t == nil {
		return b.Unknown()
	}
	switch x := t.(type) {
	case *gotypes.Alias:
		return m.AddGoType(b, gotypes.Unalias(x))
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
		if st, ok := x.Underlying().(*gotypes.Struct); ok {
			tsName := sanitizeGoTypeName(x.Obj().Name())
			if !m.emittedGoTypes[fullName] {
				m.emittedGoTypes[fullName] = true
				var opts []DeclOption
				if m.exported {
					opts = append(opts, Export())
				}
				b.AddInterface(tsName, func(ib *InterfaceBuilder) {
					m.addGoTypesStructFields(b, ib, st)
				}, opts...)
			}
			return b.Ref(tsName)
		}
		return m.AddGoType(b, x.Underlying())
	case *gotypes.Struct:
		return b.ObjectLiteral(func(ib *InterfaceBuilder) {
			m.addGoTypesStructFields(b, ib, x)
		})
	default:
		return b.Unknown()
	}
}

func (m *GoMapper) addGoTypesStructFields(b *FileBuilder, ib *InterfaceBuilder, st *gotypes.Struct) {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if !f.Exported() {
			continue
		}
		rawTag := reflect.StructTag(st.Tag(i)).Get(m.structTag)
		name, omitempty, skip := parseStructTag(f.Name(), rawTag)
		if skip {
			continue
		}
		if f.Embedded() && rawTag == "" {
			ft := f.Type()
			if ptr, ok := ft.(*gotypes.Pointer); ok {
				ft = ptr.Elem()
			}
			if underlying, ok := ft.Underlying().(*gotypes.Struct); ok {
				m.addGoTypesStructFields(b, ib, underlying)
				continue
			}
		}
		var propOpts []PropOption
		if omitempty && m.omitemptyOptional {
			propOpts = append(propOpts, Optional())
		}
		ib.Property(name, m.AddGoType(b, f.Type()), propOpts...)
	}
}

func parseStructTag(fieldName, tag string) (name string, omitempty bool, skip bool) {
	if tag == "-" {
		return "", false, true
	}
	if tag == "" {
		return fieldName, false, false
	}
	parts := strings.Split(tag, ",")
	if parts[0] != "" {
		name = parts[0]
	} else {
		name = fieldName
	}
	for _, opt := range parts[1:] {
		if opt == "omitempty" || opt == "omitzero" {
			omitempty = true
		}
	}
	return name, omitempty, false
}

func sanitizeGoTypeName(name string) string {
	// Strip Go generic instantiation suffixes like "Page[User]" -> "Page".
	if idx := strings.IndexByte(name, '['); idx >= 0 {
		return name[:idx]
	}
	return name
}

func qualifiedGoTypesName(obj *gotypes.TypeName) string {
	if obj.Pkg() == nil {
		return obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}
