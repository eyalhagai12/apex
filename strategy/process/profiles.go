package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrUnknownProfile is returned by PythonExeForProfile for a profile that
// isn't in the known catalog.
var ErrUnknownProfile = errors.New("unknown dependency profile")

// knownProfiles is the fixed catalog of dependency profiles a strategy may
// select at create time - not one shared venv (blocks per-strategy library
// needs) and not fully arbitrary per-strategy dependencies (unbounded
// build/maintenance surface). "ml" is reserved for future work (per the
// design doc's OOS) and deliberately left out of the catalog until its
// venv/requirements exist.
var knownProfiles = map[string]struct{}{
	"standard": {},
}

// IsKnownProfile reports whether profile is in the current catalog. Used
// both here (to resolve a venv) and at strategy-create time (to reject an
// unsupported profile before it's ever persisted).
func IsKnownProfile(profile string) bool {
	_, ok := knownProfiles[profile]
	return ok
}

// PythonExeForProfile resolves profile to the python executable of its
// venv, rooted at APEX_VENVS_DIR (default "./venvs"). The venv itself is
// built out-of-band by `make venvs` (see py_strategies/requirements-*.txt) -
// this only resolves the path and fails clearly if the profile or its venv
// doesn't exist, rather than silently falling back to some ambient
// "python" on PATH.
func PythonExeForProfile(profile string) (string, error) {
	if !IsKnownProfile(profile) {
		return "", fmt.Errorf("%w: %q", ErrUnknownProfile, profile)
	}

	venvsDir := os.Getenv("APEX_VENVS_DIR")
	if venvsDir == "" {
		venvsDir = "venvs"
	}

	exe := filepath.Join(venvsDir, profile, "Scripts", "python.exe")
	if _, err := os.Stat(exe); err != nil {
		return "", fmt.Errorf("profile %q venv not found at %s (run `make venvs`): %w", profile, exe, err)
	}
	return exe, nil
}
