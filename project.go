package exits

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing/fstest"

	"github.com/ironpark/exits/ts/ast"
	"github.com/ironpark/exits/ts/bundled"
	"github.com/ironpark/exits/ts/checker"
	"github.com/ironpark/exits/ts/compiler"
	"github.com/ironpark/exits/ts/core"
	"github.com/ironpark/exits/ts/tsoptions"
	"github.com/ironpark/exits/ts/tspath"
	"github.com/ironpark/exits/ts/vfs"
	"github.com/ironpark/exits/ts/vfs/iovfs"
	"github.com/ironpark/exits/ts/vfs/osvfs"
)

// Project encapsulates a compiled TypeScript program along with its backing
// virtual filesystem, root directory, and compiler host.
type Project struct {
	program         *compiler.Program
	host            compiler.CompilerHost
	fs              vfs.FS
	rootDir         tspath.RootedDirectoryPath
	caseSensitivity tspath.CaseSensitivity
	virtualFiles    map[string]string // non-nil for virtual projects
	compilerOptions *core.CompilerOptions
	config          *tsoptions.ParsedCommandLine
}

// ProjectOption configures Open, NewVirtual, or NewFromFS.
type ProjectOption func(*projectConfig)

type projectConfig struct {
	compilerOptions *core.CompilerOptions
	rootDir         string
	rootFiles       []string
	singleThreaded  bool
}

// WithCompilerOptions overrides or supplies TypeScript compiler options.
func WithCompilerOptions(opts *core.CompilerOptions) ProjectOption {
	return func(c *projectConfig) {
		c.compilerOptions = opts
	}
}

// WithRootDir sets the logical workspace root directory for virtual projects (default: "/").
func WithRootDir(dir string) ProjectOption {
	return func(c *projectConfig) {
		c.rootDir = dir
	}
}

// WithRootFiles explicitly selects which files in a virtual project act as program roots.
// When omitted in NewVirtual, all .ts/.tsx/.mts/.cts/.d.ts/.js/.jsx files are included as roots.
func WithRootFiles(files ...string) ProjectOption {
	return func(c *projectConfig) {
		c.rootFiles = append([]string(nil), files...)
	}
}

// WithSingleThreaded forces single-threaded program loading and checking.
func WithSingleThreaded(single bool) ProjectOption {
	return func(c *projectConfig) {
		c.singleThreaded = single
	}
}

// DefaultVirtualCompilerOptions returns sensible strict defaults for in-memory
// static analysis and code verification.
func DefaultVirtualCompilerOptions() *core.CompilerOptions {
	return &core.CompilerOptions{
		Target:           core.ScriptTargetES2022,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
		Strict:           core.TSTrue,
		NoEmit:           core.TSTrue,
		SkipLibCheck:     core.TSTrue,
	}
}

// Open loads a TypeScript project from an existing tsconfig.json on the OS filesystem
// (or a directory containing tsconfig.json), automatically wiring bundled lib.*.d.ts files.
func Open(ctx context.Context, tsconfigPath string, opts ...ProjectOption) (*Project, error) {
	cfg := projectConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	absPath, err := filepath.Abs(tsconfigPath)
	if err != nil {
		return nil, fmt.Errorf("resolve tsconfig path %q: %w", tsconfigPath, err)
	}

	fsys := bundled.WrapFS(osvfs.FS())
	rootedPath := tspath.RootedPathFromAbsolute(absPath)
	var configFile tspath.RootedFilePath
	if fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedPath)) {
		configFile = tspath.RootedDirectoryPathFromPath(rootedPath).ResolveFile("tsconfig.json")
	} else {
		configFile = tspath.RootedFilePathFromPath(rootedPath)
	}
	if !fsys.FileExists(configFile) {
		return nil, fmt.Errorf("tsconfig not found: %s", configFile.AsString())
	}

	parseHost := tsoptions.NewDefaultParseConfigHost(fsys)
	parsed, diags := tsoptions.GetParsedCommandLineOfConfigFile(configFile, cfg.compilerOptions, nil, parseHost, nil)
	if parsed == nil {
		if len(diags) > 0 {
			return nil, fmt.Errorf("parse tsconfig %s: %s", configFile.AsString(), FormatDiagnostic(diags[0]).String())
		}
		return nil, fmt.Errorf("failed to parse tsconfig %s", configFile.AsString())
	}

	host := compiler.NewCachedFSCompilerHost(fsys, bundled.LibPath(), nil, nil, nil)
	singleThreaded := core.TSUnknown
	if cfg.singleThreaded {
		singleThreaded = core.TSTrue
	}
	prog, err := compiler.NewProgram(ctx, compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{
			Config:         parsed,
			SingleThreaded: singleThreaded,
		},
		ProgramHosts: compiler.ProgramHosts{
			Host: host,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create program: %w", err)
	}

	return &Project{
		program:         prog,
		host:            host,
		fs:              fsys,
		rootDir:         configFile.Directory(),
		caseSensitivity: fsys.CaseSensitivity(),
		compilerOptions: parsed.CompilerOptions(),
		config:          parsed,
	}, nil
}

// NewVirtual builds a full type-checked TypeScript project entirely in memory
// from a map of file paths to source contents, with embedded lib.*.d.ts support.
func NewVirtual(ctx context.Context, files map[string]string, opts ...ProjectOption) (*Project, error) {
	cfg := projectConfig{
		rootDir: "/",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	rootDir := normalizeRootDir(cfg.rootDir)
	normalized := make(map[string]string, len(files))
	for k, v := range files {
		rel := normalizeVirtualRelPath(k, rootDir)
		normalized[rel] = v
	}

	compOpts := cfg.compilerOptions
	if compOpts == nil {
		compOpts = DefaultVirtualCompilerOptions()
	} else {
		compOpts = compOpts.Clone()
	}

	var rootFilePaths []tspath.RootedFilePath
	if len(cfg.rootFiles) > 0 {
		for _, rf := range cfg.rootFiles {
			rel := normalizeVirtualRelPath(rf, rootDir)
			rootFilePaths = append(rootFilePaths, rootDir.ResolveFile(rel))
		}
	} else {
		keys := make([]string, 0, len(normalized))
		for rel := range normalized {
			if isDefaultRootSource(rel) {
				keys = append(keys, rel)
			}
		}
		sort.Strings(keys)
		for _, rel := range keys {
			rootFilePaths = append(rootFilePaths, rootDir.ResolveFile(rel))
		}
	}

	fsys := buildVirtualFS(normalized, rootDir)
	parsed := tsoptions.NewParsedCommandLine(compOpts, rootFilePaths, nil, rootDir, tspath.CaseSensitive)
	host := compiler.NewCompilerHost(fsys, bundled.LibPath(), nil, nil, nil)

	singleThreaded := core.TSUnknown
	if cfg.singleThreaded {
		singleThreaded = core.TSTrue
	}
	prog, err := compiler.NewProgram(ctx, compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{
			Config:         parsed,
			SingleThreaded: singleThreaded,
		},
		ProgramHosts: compiler.ProgramHosts{
			Host: host,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create virtual program: %w", err)
	}

	return &Project{
		program:         prog,
		host:            host,
		fs:              fsys,
		rootDir:         rootDir,
		caseSensitivity: tspath.CaseSensitive,
		virtualFiles:    normalized,
		compilerOptions: compOpts,
		config:          parsed,
	}, nil
}

// NewFromFS builds a TypeScript project from any standard library io/fs.FS
// (such as embed.FS or os.DirFS), automatically wiring embedded lib.*.d.ts files.
func NewFromFS(ctx context.Context, fsys fs.FS, rootFiles []string, opts ...ProjectOption) (*Project, error) {
	cfg := projectConfig{
		rootDir: "/",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	rootDir := normalizeRootDir(cfg.rootDir)
	compOpts := cfg.compilerOptions
	if compOpts == nil {
		compOpts = DefaultVirtualCompilerOptions()
	} else {
		compOpts = compOpts.Clone()
	}

	wrappedFS := bundled.WrapFS(iovfs.From(fsys, tspath.CaseSensitive))
	var roots []tspath.RootedFilePath
	for _, rf := range rootFiles {
		rel := normalizeVirtualRelPath(rf, rootDir)
		roots = append(roots, rootDir.ResolveFile(rel))
	}
	parsed := tsoptions.NewParsedCommandLine(compOpts, roots, nil, rootDir, tspath.CaseSensitive)
	host := compiler.NewCachedFSCompilerHost(wrappedFS, bundled.LibPath(), nil, nil, nil)

	singleThreaded := core.TSUnknown
	if cfg.singleThreaded {
		singleThreaded = core.TSTrue
	}
	prog, err := compiler.NewProgram(ctx, compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{
			Config:         parsed,
			SingleThreaded: singleThreaded,
		},
		ProgramHosts: compiler.ProgramHosts{
			Host: host,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create program from fs.FS: %w", err)
	}

	return &Project{
		program:         prog,
		host:            host,
		fs:              wrappedFS,
		rootDir:         rootDir,
		caseSensitivity: tspath.CaseSensitive,
		compilerOptions: compOpts,
		config:          parsed,
	}, nil
}

// RawProgram returns the underlying *compiler.Program for low-level compiler access.
func (p *Project) RawProgram() *compiler.Program {
	return p.program
}

// RootDir returns the project's normalized root directory.
func (p *Project) RootDir() string {
	return p.rootDir.AsString()
}

// AllSourceFiles returns every source file in the program, including bundled lib.*.d.ts files.
func (p *Project) AllSourceFiles() []*ast.SourceFile {
	return p.program.GetSourceFiles()
}

// SourceFiles returns all non-bundled user source files in the program.
func (p *Project) SourceFiles() []*ast.SourceFile {
	all := p.program.GetSourceFiles()
	out := make([]*ast.SourceFile, 0, len(all))
	for _, sf := range all {
		if !bundled.IsBundled(sf.FileName().AsString()) {
			out = append(out, sf)
		}
	}
	return out
}

// SourceFile looks up a source file by relative path (resolved against RootDir)
// or absolute path.
func (p *Project) SourceFile(path string) *ast.SourceFile {
	rooted := p.resolveFilePath(path)
	return p.program.GetSourceFile(rooted)
}

// WithChecker acquires a *checker.Checker from the program's checker pool,
// invokes fn, and guarantees the lock is released when fn returns.
//
// Do not call WithChecker nested inside another WithChecker callback on the
// same goroutine; pass the acquired *checker.Checker directly instead.
func (p *Project) WithChecker(ctx context.Context, fn func(c *checker.Checker) error) error {
	c, done := p.program.GetTypeChecker(ctx)
	if done != nil {
		defer done()
	}
	if c == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("failed to acquire type checker")
	}
	return fn(c)
}

// WithCheckerForFile acquires a file-affined exclusive *checker.Checker,
// invokes fn, and guarantees release on return.
func (p *Project) WithCheckerForFile(ctx context.Context, file *ast.SourceFile, fn func(c *checker.Checker) error) error {
	c, done := p.program.GetTypeCheckerForFileExclusive(ctx, file)
	if done != nil {
		defer done()
	}
	if c == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("failed to acquire type checker for %s", file.FileName().AsString())
	}
	return fn(c)
}

// UpdateFile returns a new *Project with a single file updated in an in-memory
// virtual project, leveraging compiler.Program.UpdateProgram to reuse unchanged
// ASTs and module resolutions whenever possible.
func (p *Project) UpdateFile(ctx context.Context, path string, newContent string) (*Project, error) {
	if p.virtualFiles == nil {
		return nil, fmt.Errorf("UpdateFile is only supported on virtual projects created with NewVirtual")
	}

	nextFiles := maps.Clone(p.virtualFiles)
	rel := normalizeVirtualRelPath(path, p.rootDir)
	_, existed := nextFiles[rel]
	nextFiles[rel] = newContent

	if !existed {
		return NewVirtual(ctx, nextFiles, WithRootDir(p.rootDir.AsString()), WithCompilerOptions(p.compilerOptions))
	}

	nextFS := buildVirtualFS(nextFiles, p.rootDir)
	nextHost := compiler.NewCompilerHost(nextFS, bundled.LibPath(), nil, nil, nil)
	rooted := p.rootDir.ResolveFile(rel)
	pathKey := p.caseSensitivity.PathKey(rooted.AsPath())

	nextProg, _, _, err := p.program.UpdateProgram(ctx, pathKey, nextHost, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("update program for %s: %w", path, err)
	}

	return &Project{
		program:         nextProg,
		host:            nextHost,
		fs:              nextFS,
		rootDir:         p.rootDir,
		caseSensitivity: p.caseSensitivity,
		virtualFiles:    nextFiles,
		compilerOptions: p.compilerOptions,
		config:          p.config,
	}, nil
}

// EmitOption configures EmitMemory.
type EmitOption func(*compiler.EmitOptions)

// WithEmitTargets restricts emit to specific source files.
func WithEmitTargets(files ...*ast.SourceFile) EmitOption {
	return func(o *compiler.EmitOptions) {
		o.TargetSourceFiles = files
	}
}

// WithEmitOnly selects which output kinds to emit (JS only, DTS only, etc.).
func WithEmitOnly(only compiler.EmitOnly) EmitOption {
	return func(o *compiler.EmitOptions) {
		o.EmitOnly = only
	}
}

// WithForceEmit forces emission even when NoEmit is enabled in compiler options.
func WithForceEmit(force bool) EmitOption {
	return func(o *compiler.EmitOptions) {
		o.ForceEmit = force
	}
}

// EmitOutput holds files emitted in memory by EmitMemory.
type EmitOutput struct {
	Files       map[string]string
	Diagnostics []Diagnostic
	EmitSkipped bool
}

// EmitMemory runs TypeScript emit and captures all emitted .js/.d.ts/.map files
// into memory without writing anything to disk.
func (p *Project) EmitMemory(ctx context.Context, opts ...EmitOption) (*EmitOutput, error) {
	var mu sync.Mutex
	files := make(map[string]string)

	emitOpts := compiler.EmitOptions{
		WriteFile: func(fileName tspath.RootedFilePath, text string, _ *compiler.WriteFileData) error {
			mu.Lock()
			files[fileName.AsString()] = text
			mu.Unlock()
			return nil
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&emitOpts)
		}
	}

	res := p.program.Emit(ctx, emitOpts)
	if res == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("emit returned nil result")
	}

	diags := make([]Diagnostic, 0, len(res.Diagnostics))
	for _, d := range res.Diagnostics {
		diags = append(diags, FormatDiagnostic(d))
	}
	return &EmitOutput{
		Files:       files,
		Diagnostics: diags,
		EmitSkipped: res.EmitSkipped,
	}, nil
}

func (p *Project) resolveFilePath(filePath string) tspath.RootedFilePath {
	clean := strings.ReplaceAll(filePath, "\\", "/")
	if strings.HasPrefix(clean, "/") || (len(clean) >= 2 && clean[1] == ':') {
		return tspath.RootedFilePathFromNormalized(clean)
	}
	return p.rootDir.ResolveFile(clean)
}

func normalizeRootDir(dir string) tspath.RootedDirectoryPath {
	if dir == "" {
		dir = "/"
	}
	clean := strings.ReplaceAll(dir, "\\", "/")
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	return tspath.RootedDirectoryPathFromNormalized(clean)
}

func normalizeVirtualRelPath(filePath string, rootDir tspath.RootedDirectoryPath) string {
	clean := strings.ReplaceAll(filePath, "\\", "/")
	rootStr := strings.TrimSuffix(rootDir.AsString(), "/")
	if rootStr != "" && strings.HasPrefix(clean, rootStr+"/") {
		clean = strings.TrimPrefix(clean, rootStr+"/")
	}
	clean = strings.TrimPrefix(clean, "./")
	clean = strings.TrimPrefix(clean, "/")
	return clean
}

func buildVirtualFS(files map[string]string, rootDir tspath.RootedDirectoryPath) vfs.FS {
	mapFS := make(fstest.MapFS, len(files))
	prefix := strings.Trim(rootDir.AsString(), "/")
	for rel, content := range files {
		key := rel
		if prefix != "" {
			key = prefix + "/" + rel
		}
		mapFS[key] = &fstest.MapFile{
			Data: []byte(content),
			Mode: 0o644,
		}
	}
	return bundled.WrapFS(iovfs.From(mapFS, tspath.CaseSensitive))
}

func isDefaultRootSource(relPath string) bool {
	lower := strings.ToLower(relPath)
	for _, ext := range []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}
