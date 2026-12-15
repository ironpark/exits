package inspect_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ironpark/exits"
	"github.com/ironpark/exits/inspect"
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/checker"
)

func TestInspectExportsSchemaAndJSONSchemaGeneration(t *testing.T) {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"types.ts": `/** A hierarchical tree node. */
export interface TreeNode {
  /** Unique node identifier. */
  readonly id: string;
  /** Optional display label. @deprecated use title */
  label?: string;
  children: TreeNode[];
  meta: Record<string, number>;
}

export enum Status {
  Active = "active",
  Paused = "paused",
}

export type TreeSummary = Pick<TreeNode, "id" | "label">;
`,
		"api.ts": `export { TreeNode, Status, TreeSummary } from "./types";

/** Loads a tree node asynchronously. */
export async function loadTree(id: string): Promise<import("./types").TreeNode | null> {
  return null;
}
`,
	})
	if err != nil {
		t.Fatalf("NewVirtual failed: %v", err)
	}
	if diags := proj.Diagnostics(ctx); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}

	apiSF := proj.SourceFile("api.ts")
	err = proj.WithCheckerForFile(ctx, apiSF, func(c *checker.Checker) error {
		in := inspect.New(c)
		exports := in.Exports(apiSF)
		if len(exports) != 4 {
			t.Fatalf("expected 4 exports from api.ts, got %d", len(exports))
		}

		byName := make(map[string]inspect.ExportedSymbol, len(exports))
		for _, ex := range exports {
			byName[ex.Name] = ex
		}

		// 1. Recursive TreeNode interface + JSDoc + readonly/optional + Record<string, number>
		treeExp := byName["TreeNode"]
		if !treeExp.IsTypeOnly || treeExp.JSDoc.Description != "A hierarchical tree node." {
			t.Fatalf("unexpected TreeNode export metadata: %+v", treeExp)
		}
		treeInfo := in.DescribeType(treeExp.Type, treeExp.Declaration)
		if treeInfo.Kind != inspect.KindObject || len(treeInfo.Properties) != 4 {
			t.Fatalf("unexpected TreeNode TypeInfo: %+v", treeInfo)
		}

		propMap := map[string]inspect.PropertyInfo{}
		for _, p := range treeInfo.Properties {
			propMap[p.Name] = p
		}
		if !propMap["id"].Readonly || propMap["id"].Type.Primitive != "string" {
			t.Fatalf("unexpected id property: %+v", propMap["id"])
		}
		if !propMap["label"].Optional || !propMap["label"].JSDoc.HasTag("deprecated") {
			t.Fatalf("unexpected label property: %+v", propMap["label"])
		}
		children := propMap["children"].Type
		if children.Kind != inspect.KindArray || len(children.Elements) != 1 || !children.Elements[0].IsRecursive {
			t.Fatalf("expected recursive Array<TreeNode>, got: %+v", children)
		}
		meta := propMap["meta"].Type
		if len(meta.IndexInfos) != 1 || meta.IndexInfos[0].ValueType.Primitive != "number" {
			t.Fatalf("expected Record<string, number> index info, got: %+v", meta)
		}

		// 2. Enum Status
		statusInfo := in.DescribeType(byName["Status"].Type, byName["Status"].Declaration)
		if statusInfo.Kind != inspect.KindEnum || len(statusInfo.Elements) != 2 {
			t.Fatalf("unexpected Status enum TypeInfo: %+v", statusInfo)
		}

		// 3. Computed utility type Pick<TreeNode, "id" | "label"> expanded to AST + TypeInfo
		summaryExp := byName["TreeSummary"]
		summaryInfo := in.DescribeType(summaryExp.Type, summaryExp.Declaration)
		if summaryInfo.Kind != inspect.KindObject || len(summaryInfo.Properties) != 2 {
			t.Fatalf("expected Pick to resolve to 2 properties, got: %+v", summaryInfo)
		}
		expandedNode := in.ExpandTypeToAST(summaryExp.Type, summaryExp.Declaration)
		if printed := exits.PrintNode(expandedNode); !strings.Contains(printed, "id: string") {
			t.Fatalf("unexpected expanded AST for TreeSummary: %q", printed)
		}

		// 4. Async function Promise<TreeNode | null>
		fnInfo := in.DescribeType(byName["loadTree"].Type, byName["loadTree"].Declaration)
		if fnInfo.Kind != inspect.KindFunction || len(fnInfo.Signatures) != 1 {
			t.Fatalf("unexpected loadTree TypeInfo: %+v", fnInfo)
		}
		ret := fnInfo.Signatures[0].ReturnType
		if ret.Kind != inspect.KindPromise || len(ret.Elements) != 1 || ret.Elements[0].Kind != inspect.KindUnion {
			t.Fatalf("expected Promise<TreeNode | null>, got: %+v", ret)
		}

		// 5. Demonstrate generating a JSON Schema artifact from TypeInfo (Use Case 3)
		schema := toJSONSchema(summaryInfo)
		rawJSON, err := json.Marshal(schema)
		if err != nil {
			t.Fatalf("marshal json schema: %v", err)
		}
		if !strings.Contains(string(rawJSON), `"required":["id"]`) {
			t.Fatalf("unexpected generated JSON Schema: %s", rawJSON)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithCheckerForFile failed: %v", err)
	}
}

func toJSONSchema(ti *inspect.TypeInfo) map[string]any {
	switch ti.Kind {
	case inspect.KindPrimitive:
		return map[string]any{"type": ti.Primitive}
	case inspect.KindUnion:
		var anyOf []any
		for _, el := range ti.Elements {
			if el.Primitive == "undefined" {
				continue
			}
			anyOf = append(anyOf, toJSONSchema(el))
		}
		if len(anyOf) == 1 {
			return anyOf[0].(map[string]any)
		}
		return map[string]any{"anyOf": anyOf}
	case inspect.KindObject:
		props := map[string]any{}
		var required []string
		for _, p := range ti.Properties {
			props[p.Name] = toJSONSchema(p.Type)
			if !p.Optional {
				required = append(required, p.Name)
			}
		}
		res := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			res["required"] = required
		}
		return res
	default:
		return map[string]any{}
	}
}

func TestInspectBuiltinsTuplesClassesDecoratorsAndImports(t *testing.T) {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"base.ts": `export class BaseEntity {
  id: string = "";
}
export function Controller(path: string): ClassDecorator { return () => {}; }
export function Get(route: string): MethodDecorator { return () => {}; }
`,
		"service.ts": `import { BaseEntity, Controller, Get } from "./base";
import type { BaseEntity as BaseAlias } from "./base";
export * from "./base";

export interface Payload {
  createdAt: Date;
  pattern: RegExp;
  bytes: Uint8Array;
  counts: Map<string, number>;
  tags: ReadonlySet<string>;
  coords: readonly [x: number, y?: number, ...rest: string[]];
  ref?: BaseAlias;
}

@Controller("/users")
export class UserController extends BaseEntity {
  /**
   * Fetch a single user.
   * @param id - The user identifier
   */
  @Get(":id")
  getUser(id: string): Payload | null {
    return null;
  }
}
`,
	})
	if err != nil {
		t.Fatalf("NewVirtual failed: %v", err)
	}

	sf := proj.SourceFile("service.ts")

	// 1. Module dependency graph extraction via inspect.Imports
	imports := inspect.Imports(proj.RawProgram(), sf)
	if len(imports) != 3 {
		t.Fatalf("expected 3 module imports/re-exports, got %d: %+v", len(imports), imports)
	}
	if imports[0].Kind != inspect.ImportStatic || imports[0].ResolvedFile != "/base.ts" || imports[0].ResolvedSourceFile == nil {
		t.Fatalf("unexpected first import: %+v", imports[0])
	}
	if imports[1].Kind != inspect.ImportTypeOnly || len(imports[1].Names) != 1 || imports[1].Names[0] != "BaseEntity" {
		t.Fatalf("unexpected type-only import: %+v", imports[1])
	}
	if imports[2].Kind != inspect.ExportFrom || len(imports[2].Names) != 1 || imports[2].Names[0] != "*" {
		t.Fatalf("unexpected export-all entry: %+v", imports[2])
	}

	err = proj.WithCheckerForFile(ctx, sf, func(c *checker.Checker) error {
		in := inspect.New(c)
		byName := map[string]inspect.ExportedSymbol{}
		for _, exp := range in.Exports(sf) {
			byName[exp.Name] = exp
		}

		// 2. Built-ins (Date, RegExp, Uint8Array, Map, ReadonlySet) + Labeled Readonly Tuple
		payload := in.DescribeType(byName["Payload"].Type, byName["Payload"].Declaration)
		props := map[string]inspect.PropertyInfo{}
		for _, p := range payload.Properties {
			props[p.Name] = p
		}

		if props["createdAt"].Type.Kind != inspect.KindBuiltin || props["createdAt"].Type.Name != "Date" || len(props["createdAt"].Type.Properties) != 0 {
			t.Fatalf("expected Date to be KindBuiltin without prototype properties, got: %+v", props["createdAt"].Type)
		}
		if props["pattern"].Type.Kind != inspect.KindBuiltin || props["pattern"].Type.Name != "RegExp" {
			t.Fatalf("expected RegExp builtin, got: %+v", props["pattern"].Type)
		}
		if props["bytes"].Type.Kind != inspect.KindBuiltin || props["bytes"].Type.Name != "Uint8Array" {
			t.Fatalf("expected Uint8Array builtin, got: %+v", props["bytes"].Type)
		}
		if m := props["counts"].Type; m.Kind != inspect.KindMap || len(m.Elements) != 2 || m.Elements[0].Primitive != "string" || m.Elements[1].Primitive != "number" {
			t.Fatalf("expected Map<string, number>, got: %+v", m)
		}
		if s := props["tags"].Type; s.Kind != inspect.KindSet || !s.Readonly || len(s.Elements) != 1 || s.Elements[0].Primitive != "string" {
			t.Fatalf("expected ReadonlySet<string>, got: %+v", s)
		}

		coords := props["coords"].Type
		if coords.Kind != inspect.KindTuple || !coords.Readonly || len(coords.TupleElements) != 3 {
			t.Fatalf("expected readonly 3-element tuple, got: %+v", coords)
		}
		if coords.TupleElements[0].Label != "x" || coords.TupleElements[0].Optional {
			t.Fatalf("unexpected tuple elem 0: %+v", coords.TupleElements[0])
		}
		if coords.TupleElements[1].Label != "y" || !coords.TupleElements[1].Optional {
			t.Fatalf("unexpected tuple elem 1: %+v", coords.TupleElements[1])
		}
		if coords.TupleElements[2].Label != "rest" || !coords.TupleElements[2].Rest {
			t.Fatalf("unexpected tuple elem 2: %+v", coords.TupleElements[2])
		}

		// 3. Class BaseTypes, ConstructSignatures, Decorators, and @param JSDoc
		ctrlExp := byName["UserController"]
		if len(ctrlExp.Decorators) != 1 || ctrlExp.Decorators[0].Name != "Controller" || len(ctrlExp.Decorators[0].Arguments) != 1 || ctrlExp.Decorators[0].Arguments[0] != `"/users"` {
			t.Fatalf("unexpected class decorators: %+v", ctrlExp.Decorators)
		}
		ctrlInfo := in.DescribeType(ctrlExp.Type, ctrlExp.Declaration)
		if len(ctrlInfo.BaseTypes) != 1 || ctrlInfo.BaseTypes[0].Name != "BaseEntity" {
			t.Fatalf("expected BaseEntity in BaseTypes, got: %+v", ctrlInfo.BaseTypes)
		}
		ctorInfo := in.DescribeType(ctrlExp.ValueType, ctrlExp.Declaration)
		if len(ctorInfo.ConstructSignatures) == 0 {
			t.Fatalf("expected construct signatures on typeof UserController, got: %+v", ctorInfo)
		}

		var getUserProp *inspect.PropertyInfo
		for i := range ctrlInfo.Properties {
			if ctrlInfo.Properties[i].Name == "getUser" {
				getUserProp = &ctrlInfo.Properties[i]
				break
			}
		}
		if getUserProp == nil {
			t.Fatal("getUser method not found on UserController")
		}
		if len(getUserProp.Decorators) != 1 || getUserProp.Decorators[0].Name != "Get" {
			t.Fatalf("unexpected method decorators: %+v", getUserProp.Decorators)
		}
		if len(getUserProp.Type.Signatures) != 1 {
			t.Fatalf("expected 1 signature on getUser, got: %+v", getUserProp.Type)
		}
		sig := getUserProp.Type.Signatures[0]
		if len(sig.Parameters) != 1 || sig.Parameters[0].JSDoc != "The user identifier" {
			t.Fatalf("expected @param doc on id parameter, got: %+v (jsdoc=%+v)", sig.Parameters, sig.JSDoc)
		}

		// 4. Custom hook overrides Date to primitive string
		customPayload := in.DescribeType(byName["Payload"].Type, byName["Payload"].Declaration, inspect.WithCustomTypeHook(func(typ *checker.Type) (*inspect.TypeInfo, bool) {
			if typ.Symbol() != nil && typ.Symbol().Name() == "Date" {
				return &inspect.TypeInfo{Kind: inspect.KindPrimitive, Primitive: "string", Name: "ISODate"}, true
			}
			return nil, false
		}))
		for _, p := range customPayload.Properties {
			if p.Name == "createdAt" && (p.Type.Kind != inspect.KindPrimitive || p.Type.Name != "ISODate") {
				t.Fatalf("expected custom hook to override Date, got: %+v", p.Type)
			}
		}

		// Ensure Walk finds ClassDeclaration cleanly
		foundClass := false
		inspect.Walk(sf.AsNode(), func(n *ast.Node) bool {
			if n.Kind == ast.KindClassDeclaration {
				foundClass = true
				return false
			}
			return true
		})
		if !foundClass {
			t.Fatal("expected Walk to visit ClassDeclaration")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithCheckerForFile failed: %v", err)
	}
}
