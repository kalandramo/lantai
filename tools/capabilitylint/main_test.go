package main

import (
	"io"
	"path/filepath"
	"testing"
)

func TestMissingAndEmptyManifestDirectoryFail(t *testing.T) {
	root := t.TempDir()
	if checkDirectory(filepath.Join(root, "missing"), io.Discard) == nil {
		t.Fatal("missing directory passed")
	}
	if checkDirectory(root, io.Discard) == nil {
		t.Fatal("empty directory passed")
	}
}
