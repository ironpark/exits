package exits_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ironpark/exits"
	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/checker"
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/printer"
)

func TestParsePrintFormatTranspileTransform(t *testing.T) {
	if exits.TypeScriptVersion() == "" {
		t.Fatal("expected non-empty TypeScriptVersion")
	}
	if exits.UpstreamCommit == "" {
		t.Fatal("expected non-empty UpstreamCommit")
	}

	src := `export interface User{id:string;name?:string;}
export function greet(u:User):string{return "hi "+u.id;}`

	sf := exits.ParseFile("user.ts", src)
	if sf == nil || len(sf.Statements.Nodes) != 2 {
		t.Fatalf("expected 2 top-level statements, got %v", sf)
	}
	if sf.Statements.Nodes[0].Kind != ast.KindInterfaceDeclaration {
		t.Fatalf("expected InterfaceDeclaration, got %v", sf.Statements.Nodes[0].Kind)
	}

	printed := exits.PrintNode(sf.AsNode())
	if !strings.Contains(printed, "export interface User") {
		t.Fatalf("unexpected printed output:\n%s", printed)
	}

	formatted := exits.FormatSource(context.Background(), "user.ts", src, exits.WithIndentSize(2))
	if !strings.Contains(formatted, "export interface User {") {
		t.Fatalf("expected formatted output, got:\n%s", formatted)
	}

	jsOut, err := exits.Transpile(context.Background(), src, exits.WithTranspileFileName("user.ts"), exits.WithTranspileCompilerOptions(&core.CompilerOptions{
		Target: core.ScriptTargetES2022,
		Module: core.ModuleKindESNext,
	}))
	if err != nil {
		t.Fatalf("Transpile failed: %v", err)
	}
	if strings.Contains(jsOut.OutputText, "interface User") || !strings.Contains(jsOut.OutputText, "export function greet(u)") {
		t.Fatalf("unexpected transpiled JS:\n%s", jsOut.OutputText)
	}

	dtsOut, err := exits.TranspileDeclaration(context.Background(), src, exits.WithTranspileFileName("user.ts"))
	if err != nil {
		t.Fatalf("TranspileDeclaration failed: %v", err)
	}
	if !strings.Contains(dtsOut.OutputText, "export declare function greet(u: User): string;") {
		t.Fatalf("unexpected declaration emit:\n%s", dtsOut.OutputText)
	}

	// Custom AST transform via exits.Transform
	demoSF := exits.ParseFile("demo.ts", `export function oldName(x: number): number { return oldName(x - 1); }`)
	transformed := exits.Transform(demoSF, func(ec *printer.EmitContext, visitor *ast.NodeVisitor, node *ast.Node) *ast.Node {
		if node.Kind == ast.KindIdentifier && node.Text() == "oldName" {
			return ec.Factory.NewIdentifier("newName")
		}
		return visitor.VisitEachChild(node)
	})
	if !strings.Contains(transformed, "export function newName(x: number): number") || !strings.Contains(transformed, "return newName(x - 1)") {
		t.Fatalf("unexpected transformed output:\n%s", transformed)
	}
}

func TestVirtualProjectTypeCheckingAndUpdate(t *testing.T) {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"models.ts": `export interface User {
  id: string;
  age: number;
}
`,
		"index.ts": `import { User } from "./models";

export async function fetchUser(id: string): Promise<User> {
  return { id, age: 30 };
}

export const badUser: User = { id: "1", age: "not-a-number" };
`,
	})
	if err != nil {
		t.Fatalf("NewVirtual failed: %v", err)
	}

	if got := len(proj.SourceFiles()); got != 2 {
		t.Fatalf("expected 2 user source files, got %d", got)
	}

	diags := proj.Diagnostics(ctx)
	if len(diags) != 1 {
		t.Fatalf("expected 1 type diagnostic, got %d: %v", len(diags), diags)
	}
	if diags[0].Code != 2322 || diags[0].Line != 7 {
		t.Fatalf("unexpected diagnostic: %s", diags[0].String())
	}

	indexSF := proj.SourceFile("index.ts")
	if indexSF == nil {
		t.Fatal("expected index.ts source file")
	}
	err = proj.WithCheckerForFile(ctx, indexSF, func(c *checker.Checker) error {
		var fnNode *ast.Node
		for _, stmt := range indexSF.Statements.Nodes {
			if stmt.Kind == ast.KindFunctionDeclaration {
				fnNode = stmt
				break
			}
		}
		if fnNode == nil {
			t.Fatal("fetchUser function declaration not found")
		}
		fnType := c.GetTypeAtLocation(fnNode)
		if got := c.TypeToString(fnType); got != "(id: string) => Promise<User>" {
			t.Fatalf("unexpected function type: %q", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithCheckerForFile failed: %v", err)
	}

	fixed, err := proj.UpdateFile(ctx, "index.ts", `import { User } from "./models";

export async function fetchUser(id: string): Promise<User> {
  return { id, age: 30 };
}

export const goodUser: User = { id: "1", age: 42 };
`)
	if err != nil {
		t.Fatalf("UpdateFile failed: %v", err)
	}
	if diags := fixed.Diagnostics(ctx); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics after fix, got: %v", diags)
	}
}

func TestVirtualProjectEmitMemory(t *testing.T) {
	ctx := context.Background()
	opts := exits.DefaultVirtualCompilerOptions()
	opts.NoEmit = core.TSFalse
	opts.Declaration = core.TSTrue

	proj, err := exits.NewVirtual(ctx, map[string]string{
		"math.ts": `export function add(a: number, b: number): number { return a + b; }`,
	}, exits.WithCompilerOptions(opts))
	if err != nil {
		t.Fatalf("NewVirtual failed: %v", err)
	}

	out, err := proj.EmitMemory(ctx)
	if err != nil {
		t.Fatalf("EmitMemory failed: %v", err)
	}
	if out.EmitSkipped {
		t.Fatal("expected emit not to be skipped")
	}
	if !strings.Contains(out.Files["/math.js"], "export function add(a, b)") {
		t.Fatalf("unexpected /math.js: %v", out.Files)
	}
	if !strings.Contains(out.Files["/math.d.ts"], "export declare function add(a: number, b: number): number;") {
		t.Fatalf("unexpected /math.d.ts: %v", out.Files)
	}
}

func TestOpenDiskProject(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "strict": true,
    "noEmit": true
  },
  "include": ["src/**/*.ts"]
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.ts"), []byte(`export const answer: number = 42;`), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := exits.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if diags := proj.Diagnostics(context.Background()); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics, got: %v", diags)
	}
	if len(proj.SourceFiles()) != 1 {
		t.Fatalf("expected 1 user file, got %d", len(proj.SourceFiles()))
	}
}

func TestDiskProjectWithOverlayAndUpdateFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "strict": true,
    "noEmit": true
  },
  "include": ["src/**/*.ts"]
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "base.ts"), []byte(`export interface Base { id: string; }`), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	proj, err := exits.Open(ctx, dir, exits.WithOverlay(map[string]string{
		"src/generated/client.ts": `import { Base } from "../base";
export const bad: Base = { id: 123 };`,
	}))
	if err != nil {
		t.Fatalf("Open with overlay failed: %v", err)
	}
	diags := proj.Diagnostics(ctx)
	if !exits.HasErrors(diags) || len(exits.ErrorsOnly(diags)) != 1 {
		t.Fatalf("expected 1 overlay error diagnostic, got: %v", diags)
	}
	d := diags[0]
	if d.Line != 2 || d.EndLine != 2 || d.EndColumn <= d.Column || d.Length <= 0 {
		t.Fatalf("expected valid diagnostic span, got: %+v", d)
	}

	// Update overlaid file in memory without touching disk.
	fixed, err := proj.UpdateFile(ctx, "src/generated/client.ts", `import { Base } from "../base";
export const good: Base = { id: "ok" };`)
	if err != nil {
		t.Fatalf("UpdateFile on disk+overlay project failed: %v", err)
	}
	if diags := fixed.Diagnostics(ctx); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics after UpdateFile, got: %v", diags)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "src", "generated", "client.ts")); !os.IsNotExist(statErr) {
		t.Fatal("overlay file must not be written to disk")
	}
}

func TestForEachFileParallel(t *testing.T) {
	ctx := context.Background()
	proj, err := exits.NewVirtual(ctx, map[string]string{
		"a.ts": `export const a: number = 1;`,
		"b.ts": `export const b: string = "two";`,
		"c.ts": `export const c: boolean = true;`,
		"d.ts": "import { a } from \"./a\"; import { b } from \"./b\"; export const d = `${a}-${b}`;",
	})
	if err != nil {
		t.Fatalf("NewVirtual failed: %v", err)
	}

	var mu sync.Mutex
	seen := map[string]string{}
	err = proj.ForEachFileParallel(ctx, func(sf *ast.SourceFile, c *checker.Checker) error {
		var lastType string
		for _, stmt := range sf.Statements.Nodes {
			if stmt.Kind == ast.KindVariableStatement {
				decls := stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes
				for _, decl := range decls {
					lastType = c.TypeToString(c.GetTypeAtLocation(decl))
				}
			}
		}
		mu.Lock()
		seen[filepath.Base(sf.FileName().AsString())] = lastType
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("ForEachFileParallel failed: %v", err)
	}
	if len(seen) != 4 || seen["a.ts"] != "number" || seen["b.ts"] != "string" || seen["c.ts"] != "boolean" || seen["d.ts"] != "string" {
		t.Fatalf("unexpected parallel results: %+v", seen)
	}
}
