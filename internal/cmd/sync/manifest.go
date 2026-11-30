package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
)

type Manifest struct {
	Repository     string   `json:"repository"`
	Ref            string   `json:"ref"`
	Commit         string   `json:"commit"`
	Subdir         string   `json:"subdir"`
	UpstreamModule string   `json:"upstreamModule"`
	TargetModule   string   `json:"targetModule"`
	TargetDir      string   `json:"targetDir"`
	ExcludeDirs    []string `json:"excludeDirs"`
	ExcludeFiles   []string `json:"excludeFiles"`
}

func loadManifest(filePath string) (*Manifest, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", filePath, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", filePath, err)
	}
	if m.Repository == "" || m.Subdir == "" || m.UpstreamModule == "" || m.TargetModule == "" || m.TargetDir == "" {
		return nil, fmt.Errorf("manifest %s is missing required fields", filePath)
	}
	return &m, nil
}

func saveManifest(filePath string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filePath, data, 0o644); err != nil {
		return fmt.Errorf("write manifest %s: %w", filePath, err)
	}
	return nil
}

func (m *Manifest) isDirExcluded(relDir string) bool {
	relDir = strings.TrimPrefix(path.Clean(relDir), "./")
	if relDir == "." || relDir == "" {
		return false
	}
	for _, ex := range m.ExcludeDirs {
		ex = strings.Trim(path.Clean(ex), "/")
		if relDir == ex || strings.HasPrefix(relDir, ex+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(relDir, "/") {
		if seg == "testdata" {
			return true
		}
	}
	return false
}

func (m *Manifest) isFileExcluded(relFile string) bool {
	relFile = strings.TrimPrefix(path.Clean(relFile), "./")
	for _, pattern := range m.ExcludeFiles {
		if matchGlob(pattern, relFile) {
			return true
		}
	}
	return false
}

// matchGlob supports patterns using standard path.Match plus leading/infix/trailing "**".
func matchGlob(pattern, target string) bool {
	pattern = strings.TrimPrefix(pattern, "./")
	if strings.HasPrefix(pattern, "**/") && strings.HasSuffix(pattern, "/**") {
		mid := strings.TrimSuffix(strings.TrimPrefix(pattern, "**/"), "/**")
		return target == mid ||
			strings.HasPrefix(target, mid+"/") ||
			strings.HasSuffix(target, "/"+mid) ||
			strings.Contains(target, "/"+mid+"/")
	}
	if strings.HasPrefix(pattern, "**/") {
		sub := strings.TrimPrefix(pattern, "**/")
		// Match against full path, base name, and every suffix segment.
		if ok, _ := path.Match(sub, target); ok {
			return true
		}
		if ok, _ := path.Match(sub, path.Base(target)); ok {
			return true
		}
		parts := strings.Split(target, "/")
		for i := range parts {
			candidate := strings.Join(parts[i:], "/")
			if ok, _ := path.Match(sub, candidate); ok {
				return true
			}
		}
		return false
	}
	if strings.HasSuffix(pattern, "/**") {
		prefix := strings.TrimSuffix(pattern, "/**")
		return target == prefix || strings.HasPrefix(target, prefix+"/")
	}
	ok, _ := path.Match(pattern, target)
	return ok
}
