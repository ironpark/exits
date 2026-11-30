package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/ironpark/exits"
	"github.com/ironpark/exits/inspect"
	"github.com/ironpark/exits/ts/checker"
)

func main() {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"schema.ts": `/** Public user profile payload. */
export interface UserProfile {
  readonly id: string;
  nickname?: string;
  roles: ("admin" | "member")[];
  attributes: Record<string, string>;
}

export type PublicProfile = Omit<UserProfile, "attributes">;`,
	})
	if err != nil {
		log.Fatal(err)
	}

	sf := proj.SourceFile("schema.ts")
	err = proj.WithCheckerForFile(ctx, sf, func(c *checker.Checker) error {
		in := inspect.New(c)
		schemas := map[string]any{}
		for _, exp := range in.Exports(sf) {
			info := in.DescribeType(exp.Type, exp.Declaration)
			schemas[exp.Name] = toJSONSchema(info)
		}
		raw, err := json.MarshalIndent(schemas, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
}

func toJSONSchema(ti *inspect.TypeInfo) map[string]any {
	switch ti.Kind {
	case inspect.KindPrimitive:
		return map[string]any{"type": ti.Primitive}
	case inspect.KindLiteral:
		return map[string]any{"const": ti.LiteralValue}
	case inspect.KindArray:
		var itemSchema any = map[string]any{}
		if len(ti.Elements) > 0 {
			itemSchema = toJSONSchema(ti.Elements[0])
		}
		return map[string]any{"type": "array", "items": itemSchema}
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
		res := map[string]any{"type": "object"}
		if len(ti.Properties) > 0 {
			props := map[string]any{}
			var required []string
			for _, p := range ti.Properties {
				props[p.Name] = toJSONSchema(p.Type)
				if !p.Optional {
					required = append(required, p.Name)
				}
			}
			res["properties"] = props
			if len(required) > 0 {
				res["required"] = required
			}
		}
		if len(ti.IndexInfos) > 0 {
			res["additionalProperties"] = toJSONSchema(ti.IndexInfos[0].ValueType)
		}
		return res
	default:
		return map[string]any{}
	}
}
