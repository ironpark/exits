package exits

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"golang.org/x/sync/errgroup"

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
	"github.com/ironpark/exits/ts/vfs/wrapvfs"
)

// Project encapsulates a compiled TypeScript program along with its backing
// virtual filesystem, overlay files, root directory, and compiler host.
type Project struct {
	program         *compiler.Program
	host            compiler.CompilerHost
	baseFS          vfs.FS // underlying FS before overlays (nil for pure NewVirtual)
	fs              vfs.FS
	rootDir         tspath.RootedDirectoryPath
	caseSensitivity tspath.CaseSensitivity
	virtualFiles    map[string]string // non-nil for virtual projects
	overlays        map[string]string // relative-to-rootDir overlays for Open / NewFromFS
	compilerOptions *core.CompilerOptions
	config          *tsoptions.ParsedCommandLine
	singleThreaded  bool
}

// ProjectOption configures Open, NewVirtual, or NewFromFS.
type ProjectOption func(*projectConfig)

type projectConfig struct {
	compilerOptions *core.CompilerOptions
	rootDir         string
	rootFiles       []string
	overlays        map[string]string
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

// WithRootFiles explicitly selects which files act as program roots.
// When omitted in NewVirtual, all .ts/.tsx/.mts/.cts/.d.ts/.js/.jsx files are included as roots.
func WithRootFiles(files ...string) ProjectOption {
	return func(c *projectConfig) {
		c.rootFiles = append([]string(nil), files...)
	}
}

// WithOverlay layers in-memory file contents on top of a disk (Open) or fs.FS
// (NewFromFS) project without touching the filesystem. Paths may be relative to
// the project root or absolute.
func WithOverlay(files map[string]string) ProjectOption {
	return func(c *projectConfig) {
		if len(files) == 0 {
			return
		}
		if c.overlays == nil {
			c.overlays = make(map[string]string, len(files))
		}
		maps.Copy(c.overlays, files)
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
// (or a directory containing tsconfig.json), automatically wiring bundled lib.*.d.ts
// files and any in-memory overlays configured via WithOverlay.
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

	baseFS := bundled.WrapFS(osvfs.FS())
	rootedPath := tspath.RootedPathFromAbsolute(absPath)
	var configFile tspath.RootedFilePath
	if baseFS.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedPath)) {
		configFile = tspath.RootedDirectoryPathFromPath(rootedPath).ResolveFile("tsconfig.json")
	} else {
		configFile = tspath.RootedFilePathFromPath(rootedPath)
	}
	rootDir := configFile.Directory()

	overlays := normalizeOverlayMap(cfg.overlays, rootDir)
	fsys := baseFS
	if len(overlays) > 0 {
		fsys = wrapWithOverlays(baseFS, rootDir, overlays)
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
		baseFS:          baseFS,
		fs:              fsys,
		rootDir:         rootDir,
		caseSensitivity: fsys.CaseSensitivity(),
		overlays:        overlays,
		compilerOptions: parsed.CompilerOptions(),
		config:          parsed,
		singleThreaded:  cfg.singleThreaded,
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
	normalized := make(map[string]string, len(files)+len(cfg.overlays))
	for k, v := range files {
		rel := normalizeVirtualRelPath(k, rootDir)
		normalized[rel] = v
	}
	for k, v := range cfg.overlays {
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
		singleThreaded:  cfg.singleThreaded,
	}, nil
}

// NewFromFS builds a TypeScript project from any standard library io/fs.FS
// (such as embed.FS or os.DirFS), automatically wiring embedded lib.*.d.ts files
// and any overlays configured via WithOverlay.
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

	baseFS := bundled.WrapFS(iovfs.From(fsys, tspath.CaseSensitive))
	overlays := normalizeOverlayMap(cfg.overlays, rootDir)
	wrappedFS := baseFS
	if len(overlays) > 0 {
		wrappedFS = wrapWithOverlays(baseFS, rootDir, overlays)
	}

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
		baseFS:          baseFS,
		fs:              wrappedFS,
		rootDir:         rootDir,
		caseSensitivity: tspath.CaseSensitive,
		overlays:        overlays,
		compilerOptions: compOpts,
		config:          parsed,
		singleThreaded:  cfg.singleThreaded,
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

// ForEachFileParallel invokes fn concurrently across all non-bundled user source
// files in the project, acquiring an exclusive file-affined *checker.Checker per
// file from TypeScript 7's partitioned checker pool.
//
// Callbacks may run concurrently on different goroutines, so callers must
// synchronize writes to shared state. Returning a non-nil error cancels
// remaining work and returns the first error.
func (p *Project) ForEachFileParallel(ctx context.Context, fn func(sf *ast.SourceFile, c *checker.Checker) error) error {
	files := p.SourceFiles()
	if len(files) == 0 || fn == nil {
		return nil
	}
	if p.singleThreaded || len(files) == 1 {
		for _, sf := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := p.WithCheckerForFile(ctx, sf, func(c *checker.Checker) error {
				return fn(sf, c)
			}); err != nil {
				return err
			}
		}
		return nil
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.GOMAXPROCS(0))
	for _, sf := range files {
		sf := sf
		g.Go(func() error {
			return p.WithCheckerForFile(gctx, sf, func(c *checker.Checker) error {
				return fn(sf, c)
			})
		})
	}
	return g.Wait()
}

// UpdateFile returns a new *Project with a single file updated in memory,
// leveraging compiler.Program.UpdateProgram to reuse unchanged ASTs and module
// resolutions whenever possible. Works on virtual, disk (Open), and fs.FS projects.
func (p *Project) UpdateFile(ctx context.Context, path string, newContent string) (*Project, error) {
	if p.virtualFiles != nil {
		nextFiles := maps.Clone(p.virtualFiles)
		rel := normalizeVirtualRelPath(path, p.rootDir)
		_, existed := nextFiles[rel]
		nextFiles[rel] = newContent

		if !existed {
			return NewVirtual(ctx, nextFiles, WithRootDir(p.rootDir.AsString()), WithCompilerOptions(p.compilerOptions), WithSingleThreaded(p.singleThreaded))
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
			singleThreaded:  p.singleThreaded,
		}, nil
	}

	// Disk or fs.FS backed project: layer updated content as an in-memory overlay.
	nextOverlays := make(map[string]string, len(p.overlays)+1)
	maps.Copy(nextOverlays, p.overlays)
	rooted := p.resolveFilePath(path)
	key := p.caseSensitivity.PathKey(rooted.AsPath())
	rel := normalizeOverlayKey(path, p.rootDir)
	nextOverlays[rel] = newContent

	nextFS := wrapWithOverlays(p.baseFS, p.rootDir, nextOverlays)
	nextHost := compiler.NewCachedFSCompilerHost(nextFS, bundled.LibPath(), nil, nil, nil)

	var nextProg *compiler.Program
	var err error
	if p.program.GetSourceFileByPath(key) != nil {
		nextProg, _, _, err = p.program.UpdateProgram(ctx, key, nextHost, nil, nil)
	} else {
		singleThreaded := core.TSUnknown
		if p.singleThreaded {
			singleThreaded = core.TSTrue
		}
		nextProg, err = compiler.NewProgram(ctx, compiler.ProgramOptions{
			ProgramConfig: compiler.ProgramConfig{
				Config:         p.config,
				SingleThreaded: singleThreaded,
			},
			ProgramHosts: compiler.ProgramHosts{
				Host: nextHost,
			},
		})
	}
	if err != nil {
		return nil, fmt.Errorf("update overlay program for %s: %w", path, err)
	}

	return &Project{
		program:         nextProg,
		host:            nextHost,
		baseFS:          p.baseFS,
		fs:              nextFS,
		rootDir:         p.rootDir,
		caseSensitivity: p.caseSensitivity,
		overlays:        nextOverlays,
		compilerOptions: p.compilerOptions,
		config:          p.config,
		singleThreaded:  p.singleThreaded,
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

func normalizeOverlayKey(filePath string, rootDir tspath.RootedDirectoryPath) string {
	clean := strings.ReplaceAll(filePath, "\\", "/")
	if strings.HasPrefix(clean, "/") || (len(clean) >= 2 && clean[1] == ':') {
		return tspath.RootedFilePathFromNormalized(clean).AsString()
	}
	return rootDir.ResolveFile(strings.TrimPrefix(clean, "./")).AsString()
}

func normalizeOverlayMap(in map[string]string, rootDir tspath.RootedDirectoryPath) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[normalizeOverlayKey(k, rootDir)] = v
	}
	return out
}

type overlayFileInfo struct {
	name string
	size int64
	dir  bool
}

func (fi *overlayFileInfo) Name() string { return fi.name }
func (fi *overlayFileInfo) Size() int64  { return fi.size }
func (fi *overlayFileInfo) Mode() fs.FileMode {
	if fi.dir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (fi *overlayFileInfo) ModTime() time.Time { return time.Time{} }
func (fi *overlayFileInfo) IsDir() bool        { return fi.dir }
func (fi *overlayFileInfo) Sys() any           { return nil }

func wrapWithOverlays(base vfs.FS, rootDir tspath.RootedDirectoryPath, overlays map[string]string) vfs.FS {
	cs := base.CaseSensitivity()
	fileByKey := make(map[tspath.PathKey]string, len(overlays))
	dirFiles := make(map[tspath.PathKey][]string)
	dirSubdirs := make(map[tspath.PathKey][]string)
	knownDirs := make(map[tspath.PathKey]bool)

	addUnique := func(m map[tspath.PathKey][]string, k tspath.PathKey, val string) {
		for _, existing := range m[k] {
			if existing == val {
				return
			}
		}
		m[k] = append(m[k], val)
	}

	for absPath, content := range overlays {
		rf := tspath.RootedFilePathFromNormalized(absPath)
		fileByKey[cs.PathKey(rf.AsPath())] = content

		parent := rf.Directory()
		parentKey := cs.PathKey(parent.AsPath())
		addUnique(dirFiles, parentKey, rf.BaseName())
		knownDirs[parentKey] = true

		// Register synthetic ancestor directories up to rootDir (or filesystem root).
		cur := parent
		for {
			curParent := cur.AsPath().Directory()
			if curParent == cur {
				break
			}
			curParentKey := cs.PathKey(curParent.AsPath())
			addUnique(dirSubdirs, curParentKey, cur.BaseName())
			knownDirs[curParentKey] = true
			if cur == rootDir {
				break
			}
			cur = curParent
		}
	}

	return wrapvfs.Wrap(base, wrapvfs.Replacements{
		FileExists: func(p tspath.RootedFilePath) bool {
			if _, ok := fileByKey[cs.PathKey(p.AsPath())]; ok {
				return true
			}
			return base.FileExists(p)
		},
		ReadFile: func(p tspath.RootedFilePath) (string, bool) {
			if content, ok := fileByKey[cs.PathKey(p.AsPath())]; ok {
				return content, true
			}
			return base.ReadFile(p)
		},
		DirectoryExists: func(p tspath.RootedDirectoryPath) bool {
			if knownDirs[cs.PathKey(p.AsPath())] {
				return true
			}
			return base.DirectoryExists(p)
		},
		GetAccessibleEntries: func(p tspath.RootedDirectoryPath) vfs.Entries {
			entries := base.GetAccessibleEntries(p)
			dk := cs.PathKey(p.AsPath())
			extraFiles := dirFiles[dk]
			extraDirs := dirSubdirs[dk]
			if len(extraFiles) == 0 && len(extraDirs) == 0 {
				return entries
			}
			seenF := make(map[string]bool, len(entries.Files)+len(extraFiles))
			files := make([]string, 0, len(entries.Files)+len(extraFiles))
			for _, f := range entries.Files {
				seenF[f] = true
				files = append(files, f)
			}
			for _, f := range extraFiles {
				if !seenF[f] {
					seenF[f] = true
					files = append(files, f)
				}
			}
			seenD := make(map[string]bool, len(entries.Directories)+len(extraDirs))
			dirs := make([]string, 0, len(entries.Directories)+len(extraDirs))
			for _, d := range entries.Directories {
				seenD[d] = true
				dirs = append(dirs, d)
			}
			for _, d := range extraDirs {
				if !seenD[d] {
					seenD[d] = true
					dirs = append(dirs, d)
				}
			}
			sort.Strings(files)
			sort.Strings(dirs)
			return vfs.Entries{Files: files, Directories: dirs}
		},
		Stat: func(p tspath.RootedPath) vfs.FileInfo {
			pk := cs.PathKey(p)
			if content, ok := fileByKey[pk]; ok {
				return &overlayFileInfo{name: p.BaseName(), size: int64(len(content)), dir: false}
			}
			if knownDirs[pk] {
				if info := base.Stat(p); info != nil {
					return info
				}
				return &overlayFileInfo{name: p.BaseName(), dir: true}
			}
			return base.Stat(p)
		},
		Realpath: func(p tspath.RootedPath) tspath.RootedPath {
			pk := cs.PathKey(p)
			if _, ok := fileByKey[pk]; ok {
				return p
			}
			if knownDirs[pk] && !base.DirectoryExists(tspath.RootedDirectoryPathFromPath(p)) {
				return p
			}
			return base.Realpath(p)
		},
	})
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
