package inspect

import (
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/compiler"
)

// ImportKind classifies a module dependency reference inside a TypeScript file.
type ImportKind string

const (
	ImportStatic   ImportKind = "import"
	ImportTypeOnly ImportKind = "importType"
	ExportFrom     ImportKind = "exportFrom"
	DynamicImport  ImportKind = "dynamicImport"
)

// ImportInfo describes a module import or re-export statement and, when a
// *compiler.Program is supplied, its TypeScript-resolved target file.
type ImportInfo struct {
	Specifier          string
	Kind               ImportKind
	Names              []string        // Bound/exported names ("default", "*" for namespace/star)
	ResolvedFile       string          // Normalized resolved path, or "" if unresolved
	ResolvedSourceFile *ast.SourceFile // Target SourceFile inside the program (nil if unresolved)
	IsExternal         bool            // True when resolved from node_modules
	Node               *ast.Node
}

// Imports extracts all static imports, type-only imports, re-exports, and
// dynamic imports from sf. If prog is non-nil, each specifier is resolved using
// TypeScript's module resolver (honoring tsconfig paths, baseUrl, and package.json).
func Imports(prog *compiler.Program, sf *ast.SourceFile) []ImportInfo {
	if sf == nil {
		return nil
	}
	specs := sf.Imports()
	if len(specs) == 0 {
		return nil
	}

	out := make([]ImportInfo, 0, len(specs))
	for _, spec := range specs {
		if spec == nil {
			continue
		}
		info := ImportInfo{
			Specifier: spec.Text(),
			Kind:      ImportStatic,
			Node:      spec.Parent,
		}

		parent := spec.Parent
		if parent != nil {
			switch parent.Kind {
			case ast.KindImportDeclaration:
				decl := parent.AsImportDeclaration()
				if decl.ImportClause != nil {
					clause := decl.ImportClause.AsImportClause()
					if clause.IsTypeOnly() {
						info.Kind = ImportTypeOnly
					}
					if clause.Name() != nil {
						info.Names = append(info.Names, "default")
					}
					if clause.NamedBindings != nil {
						switch clause.NamedBindings.Kind {
						case ast.KindNamespaceImport:
							info.Names = append(info.Names, "*")
						case ast.KindNamedImports:
							ni := clause.NamedBindings.AsNamedImports()
							if ni.Elements != nil {
								for _, el := range ni.Elements.Nodes {
									sp := el.AsImportSpecifier()
									if sp.PropertyName != nil {
										info.Names = append(info.Names, sp.PropertyName.Text())
									} else if sp.Name() != nil {
										info.Names = append(info.Names, sp.Name().Text())
									}
								}
							}
						}
					}
				}
			case ast.KindExportDeclaration:
				decl := parent.AsExportDeclaration()
				info.Kind = ExportFrom
				if decl.ExportClause == nil {
					info.Names = append(info.Names, "*")
				} else if decl.ExportClause.Kind == ast.KindNamespaceExport {
					info.Names = append(info.Names, "*")
				} else if decl.ExportClause.Kind == ast.KindNamedExports {
					ne := decl.ExportClause.AsNamedExports()
					if ne.Elements != nil {
						for _, el := range ne.Elements.Nodes {
							sp := el.AsExportSpecifier()
							if sp.PropertyName != nil {
								info.Names = append(info.Names, sp.PropertyName.Text())
							} else if sp.Name() != nil {
								info.Names = append(info.Names, sp.Name().Text())
							}
						}
					}
				}
			case ast.KindCallExpression:
				info.Kind = DynamicImport
			case ast.KindLiteralType:
				// import("./foo").Bar type-query expression
				info.Kind = ImportTypeOnly
			}
		}

		if prog != nil && ast.IsStringLiteralLike(spec) {
			if resolved := prog.GetResolvedModuleFromModuleSpecifier(sf, spec); resolved != nil {
				info.ResolvedFile = resolved.ResolvedFileName.AsString()
				info.IsExternal = resolved.IsExternalLibraryImport
				info.ResolvedSourceFile = prog.GetSourceFileForResolvedModule(resolved)
			}
		}
		out = append(out, info)
	}
	return out
}
