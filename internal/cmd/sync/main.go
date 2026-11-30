package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "exits sync failed: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	manifestPath := flag.String("manifest", "upstream.json", "path to upstream manifest JSON")
	refOverride := flag.String("ref", "", "override upstream git ref/tag/commit to sync")
	localSrc := flag.String("local-src", "", "use an existing local tsc/ directory instead of cloning upstream")
	updateManifest := flag.Bool("update-manifest", false, "write resolved commit SHA back to upstream.json")
	skipVerify := flag.Bool("skip-verify", false, "skip go build verification after sync")
	flag.Parse()

	m, err := loadManifest(*manifestPath)
	if err != nil {
		return err
	}

	var tscDir string
	commit := m.Commit
	if *localSrc != "" {
		tscDir = *localSrc
		if rev, err := runGit(filepath.Dir(tscDir), "rev-parse", "HEAD"); err == nil && rev != "" {
			commit = rev
		}
	} else {
		var cleanup func()
		tscDir, commit, cleanup, err = fetchUpstream(m, *refOverride)
		if err != nil {
			return err
		}
		defer cleanup()
	}

	internalSrc := filepath.Join(tscDir, "internal")
	if _, err := os.Stat(internalSrc); err != nil {
		return fmt.Errorf("upstream internal directory not found at %s: %w", internalSrc, err)
	}

	targetRoot := m.TargetDir
	fmt.Printf("Syncing %s (%s) -> %s/\n", m.Repository, shortSHA(commit), targetRoot)

	// 1. Wipe target directory completely to prevent stale files.
	if err := os.RemoveAll(targetRoot); err != nil {
		return fmt.Errorf("clean target dir %s: %w", targetRoot, err)
	}
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return fmt.Errorf("create target dir %s: %w", targetRoot, err)
	}

	oldPrefix := strings.TrimSuffix(m.UpstreamModule, "/") + "/internal/"
	newPrefix := strings.TrimSuffix(m.TargetModule, "/") + "/" + strings.Trim(m.TargetDir, "/") + "/"

	var copiedFiles, rewrittenGoFiles, rewrittenImports int
	var skippedLinkname []string

	err = filepath.WalkDir(internalSrc, func(srcPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(internalSrc, srcPath)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)

		if d.IsDir() {
			if m.isDirExcluded(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		if m.isFileExcluded(relSlash) {
			return nil
		}

		dstPath := filepath.Join(targetRoot, rel)
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}

		data, err := os.ReadFile(srcPath)
		if err != nil {
			return err
		}

		if strings.HasSuffix(relSlash, ".go") {
			if bytes.Contains(data, []byte("//go:linkname ")) {
				skippedLinkname = append(skippedLinkname, relSlash)
			}
			rewritten, n, err := rewriteGoImports(relSlash, data, m.UpstreamModule, oldPrefix, newPrefix)
			if err != nil {
				return err
			}
			data = rewritten
			rewrittenGoFiles++
			rewrittenImports += n
		}

		if err := os.WriteFile(dstPath, data, 0o644); err != nil {
			return err
		}
		copiedFiles++
		return nil
	})
	if err != nil {
		return err
	}

	if len(skippedLinkname) > 0 {
		return fmt.Errorf("synced output contains //go:linkname directives in %v; add them to excludeDirs/excludeFiles", skippedLinkname)
	}

	// 2. Apply additive overlays from overlays/<pkg>/*.go if present.
	overlayCount, err := applyOverlays("overlays", targetRoot)
	if err != nil {
		return err
	}

	// 3. Copy upstream LICENSE into ts/LICENSE.
	if err := syncLicense(tscDir, targetRoot); err != nil {
		return err
	}

	// 4. Write provenance docs and generated upstream constants.
	if err := writeProvenance(m, commit, copiedFiles); err != nil {
		return err
	}

	// 5. Sync required dependencies from upstream go.mod and run go mod tidy.
	if err := syncGoMod(filepath.Join(tscDir, "go.mod"), "go.mod"); err != nil {
		return err
	}

	if *updateManifest {
		m.Commit = commit
		if *refOverride != "" {
			m.Ref = *refOverride
		}
		if err := saveManifest(*manifestPath, m); err != nil {
			return err
		}
	}

	fmt.Printf("Synced %d files (%d .go files, %d import specs rewritten, %d overlays applied).\n",
		copiedFiles, rewrittenGoFiles, rewrittenImports, overlayCount)

	if !*skipVerify {
		fmt.Printf("Verifying build: go build ./%s/...\n", targetRoot)
		cmd := exec.Command("go", "build", "./"+targetRoot+"/...")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("go build verification failed: %w", err)
		}
	}

	return nil
}

func applyOverlays(overlayRoot, targetRoot string) (int, error) {
	if _, err := os.Stat(overlayRoot); os.IsNotExist(err) {
		return 0, nil
	}
	count := 0
	err := filepath.WalkDir(overlayRoot, func(srcPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(overlayRoot, srcPath)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(targetRoot, rel)
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dstPath, data, 0o644); err != nil {
			return err
		}
		count++
		return nil
	})
	return count, err
}

func syncLicense(tscDir, targetRoot string) error {
	src := filepath.Join(tscDir, "LICENSE")
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read upstream LICENSE: %w", err)
	}
	if err := os.WriteFile(filepath.Join(targetRoot, "LICENSE"), data, 0o644); err != nil {
		return err
	}
	if _, err := os.Stat("LICENSE"); os.IsNotExist(err) {
		if err := os.WriteFile("LICENSE", data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeProvenance(m *Manifest, commit string, fileCount int) error {
	doc := fmt.Sprintf(`# Synced Upstream Compiler Packages (`+"`%s/`"+`)

> **DO NOT EDIT FILES IN THIS DIRECTORY MANUALLY.**
>
> This directory is mechanically generated by `+"`go run ./internal/cmd/sync`"+` from
> %s (`+"`%s/internal`"+`).

- **Upstream Repository**: %s
- **Ref**: `+"`%s`"+`
- **Commit**: `+"`%s`"+`
- **Synced Files**: %d
`, m.TargetDir, m.Repository, m.Subdir, m.Repository, m.Ref, commit, fileCount)

	if err := os.WriteFile(filepath.Join(m.TargetDir, "DOC.md"), []byte(doc), 0o644); err != nil {
		return err
	}

	gen := fmt.Sprintf(`// Code generated by internal/cmd/sync; DO NOT EDIT.

package exits

const (
	// UpstreamRepository is the upstream TypeScript Git repository tracked by exits.
	UpstreamRepository = %q
	// UpstreamRef is the upstream Git ref tracked in upstream.json.
	UpstreamRef = %q
	// UpstreamCommit is the exact upstream Git commit SHA synced into ts/.
	UpstreamCommit = %q
)
`, m.Repository, m.Ref, commit)

	return os.WriteFile("upstream_generated.go", []byte(gen), 0o644)
}

// syncGoMod extracts require directives from upstream go.mod, merges them with
// the local go.mod (preserving module & go version), and runs `go mod tidy`.
func syncGoMod(upstreamModPath, localModPath string) error {
	upReqs, upGoVer, err := parseGoModRequires(upstreamModPath)
	if err != nil {
		return err
	}
	localData, err := os.ReadFile(localModPath)
	if err != nil {
		return err
	}
	var moduleLine string
	localReqs, localGoVer, _ := parseGoModRequires(localModPath)
	scanner := bufio.NewScanner(bytes.NewReader(localData))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "module ") {
			moduleLine = line
			break
		}
	}
	if moduleLine == "" {
		return fmt.Errorf("missing module directive in %s", localModPath)
	}
	goVer := localGoVer
	if upGoVer != "" {
		goVer = upGoVer
	}

	merged := make(map[string]string, len(localReqs)+len(upReqs))
	for k, v := range localReqs {
		merged[k] = v
	}
	for k, v := range upReqs {
		merged[k] = v
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s\n\ngo %s\n", moduleLine, goVer)
	if len(keys) > 0 {
		buf.WriteString("\nrequire (\n")
		for _, k := range keys {
			fmt.Fprintf(&buf, "\t%s %s\n", k, merged[k])
		}
		buf.WriteString(")\n")
	}

	if err := os.WriteFile(localModPath, buf.Bytes(), 0o644); err != nil {
		return err
	}

	cmd := exec.Command("go", "mod", "tidy")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go mod tidy: %w", err)
	}
	return nil
}

func parseGoModRequires(filePath string) (map[string]string, string, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, "", err
	}
	reqs := make(map[string]string)
	var goVer string
	inRequire := false

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "go ") {
			goVer = strings.TrimSpace(strings.TrimPrefix(line, "go "))
			continue
		}
		if line == "require (" {
			inRequire = true
			continue
		}
		if inRequire {
			if line == ")" {
				inRequire = false
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				reqs[fields[0]] = fields[1]
			}
			continue
		}
		if strings.HasPrefix(line, "require ") {
			fields := strings.Fields(strings.TrimPrefix(line, "require "))
			if len(fields) >= 2 {
				reqs[fields[0]] = fields[1]
			}
		}
	}
	return reqs, goVer, scanner.Err()
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
