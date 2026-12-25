// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func samplePackage(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "sample")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRenderDocumentation(t *testing.T) {
	root := samplePackage(t, "// Package sample is an example.\npackage sample\n\n// Public reports a value.\nfunc Public() string { return \"private implementation\" }\n")
	r, err := load(root, "internal/sample", "example.com/project")
	if err != nil {
		t.Fatal(err)
	}
	md, page := render(r)
	for _, output := range []string{md, page} {
		if !strings.Contains(output, "Public reports a value.") || !strings.Contains(output, "func Public() string") || strings.Contains(output, "private implementation") {
			t.Fatal("documentation must include comments and signatures, not function bodies")
		}
	}
	if !strings.Contains(page, "id=\"Public\"") || !strings.Contains(md, "#Public") {
		t.Fatal("missing symbol index link")
	}
}

func TestMissingDocumentation(t *testing.T) {
	root := samplePackage(t, "// Package sample is an example.\npackage sample\nfunc Undocumented() {}\n")
	if _, err := load(root, "internal/sample", "example.com/project"); err == nil || !strings.Contains(err.Error(), "Undocumented") {
		t.Fatalf("missing documentation was not detected: %v", err)
	}
}
