package main

import (
	"context"
	"fmt"
	"log"

	"github.com/ironpark/exits"
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/checker"
)

func main() {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"domain.ts": `export interface Account {
  readonly id: string;
  balance: number;
}`,
		"service.ts": `import { Account } from "./domain";

export function deposit(acc: Account, amount: number): Account {
  return { ...acc, balance: acc.balance + amount };
}

export const invalid: Account = { id: "a1", balance: "100" };`,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("=== Diagnostics ===")
	for _, d := range proj.Diagnostics(ctx) {
		fmt.Println(d.String())
	}

	serviceSF := proj.SourceFile("service.ts")
	err = proj.WithCheckerForFile(ctx, serviceSF, func(c *checker.Checker) error {
		fmt.Println("\n=== Inferred Function Types ===")
		for _, stmt := range serviceSF.Statements.Nodes {
			if stmt.Kind == ast.KindFunctionDeclaration {
				t := c.GetTypeAtLocation(stmt)
				fmt.Printf("%s: %s\n", stmt.Name().Text(), c.TypeToString(t))
			}
		}
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
}
