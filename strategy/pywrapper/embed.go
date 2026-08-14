// Package pywrapper embeds the static Python wrapper entrypoint that gets
// (re)written fresh into every strategy's deploy directory next to the
// uploaded user_strategy.py - see domain.Strategy.WrapperPath/UserCodePath
// and the design doc's "wrapper composition" note.
package pywrapper

import (
	_ "embed"
	"os"
	"path/filepath"
)

//go:embed wrapper.py
var Template []byte

// WriteTo (re)writes the wrapper template into dir as wrapper.py, creating
// dir if needed, and returns the path written to. Called on every deploy so
// a wrapper.py written before a Go binary upgrade never goes stale - it's
// never uploaded to or read from MinIO, only user_strategy.py is.
func WriteTo(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "wrapper.py")
	if err := os.WriteFile(path, Template, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
