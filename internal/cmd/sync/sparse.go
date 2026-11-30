package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// fetchUpstream performs a blobless shallow sparse checkout of the required
// upstream TypeScript tsc files into a temporary directory and returns the
// checkout root path, resolved commit SHA, and a cleanup function.
func fetchUpstream(m *Manifest, refOverride string) (checkoutDir string, commit string, cleanup func(), err error) {
	tmpDir, err := os.MkdirTemp("", "exits-sync-*")
	if err != nil {
		return "", "", nil, fmt.Errorf("create temp dir: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }

	targetRef := m.Commit
	if refOverride != "" {
		targetRef = refOverride
	} else if targetRef == "" {
		targetRef = m.Ref
	}
	if targetRef == "" {
		targetRef = "main"
	}

	if _, err := runGit("", "init", tmpDir); err != nil {
		cleanup()
		return "", "", nil, err
	}
	if _, err := runGit(tmpDir, "remote", "add", "origin", m.Repository); err != nil {
		cleanup()
		return "", "", nil, err
	}
	if _, err := runGit(tmpDir, "sparse-checkout", "init", "--no-cone"); err != nil {
		cleanup()
		return "", "", nil, err
	}

	sub := "/" + strings.Trim(m.Subdir, "/")
	sparsePatterns := []string{
		sub + "/go.mod",
		sub + "/go.sum",
		sub + "/LICENSE",
		sub + "/CHANGES.md",
		sub + "/internal/**",
		"!" + sub + "/internal/**/testdata/**",
		"!" + sub + "/internal/**/*_test.go",
	}
	args := append([]string{"sparse-checkout", "set"}, sparsePatterns...)
	if _, err := runGit(tmpDir, args...); err != nil {
		cleanup()
		return "", "", nil, err
	}

	if _, err := runGit(tmpDir, "fetch", "--depth=1", "--filter=blob:none", "origin", targetRef); err != nil {
		cleanup()
		return "", "", nil, err
	}
	if _, err := runGit(tmpDir, "checkout", "FETCH_HEAD"); err != nil {
		cleanup()
		return "", "", nil, err
	}
	commit, err = runGit(tmpDir, "rev-parse", "HEAD")
	if err != nil {
		cleanup()
		return "", "", nil, err
	}

	return filepath.Join(tmpDir, m.Subdir), commit, cleanup, nil
}
