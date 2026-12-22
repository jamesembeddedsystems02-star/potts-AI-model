//go:build embedengine

package main

import (
	"bytes"
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed enginefiles/*
var engineFS embed.FS

func unpackEngine(dataDir string) (string, error) {
	dir := filepath.Join(dataDir, "engine-"+Version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, fs.WalkDir(engineFS, "enginefiles", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := engineFS.ReadFile(p)
		if err != nil {
			return err
		}
		out := filepath.Join(dir, d.Name())
		if old, e := os.ReadFile(out); e == nil && bytes.Equal(old, b) { // re-written if damaged or changed
			return nil
		}
		return os.WriteFile(out, b, 0o700)
	})
}
