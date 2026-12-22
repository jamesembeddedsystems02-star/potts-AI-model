//go:build !embedengine

package main

import (
	"os"
	"path/filepath"
)

func unpackEngine(string) (string, error) {
	e, err := os.Executable()
	return filepath.Join(filepath.Dir(e), "engine"), err
}
