package inspect_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ironpark/exits"
	"github.com/ironpark/exits/inspect"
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
