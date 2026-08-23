package process

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPythonExeForProfile_UnknownProfile(t *testing.T) {
	_, err := PythonExeForProfile("nonexistent")
	if err == nil {
		t.Fatal("expected error for unknown profile, got nil")
	}
}

func TestPythonExeForProfile_MlReservedNotKnown(t *testing.T) {
	if IsKnownProfile("ml") {
		t.Fatal(`"ml" should not be a known profile yet - it's a reserved placeholder per the design doc's OOS`)
	}
}

func TestPythonExeForProfile_ResolvesFromVenvsDir(t *testing.T) {
	dir := t.TempDir()
	pyDir := filepath.Join(dir, "standard", "Scripts")
	if err := os.MkdirAll(pyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pyExe := filepath.Join(pyDir, "python.exe")
	if err := os.WriteFile(pyExe, []byte(""), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("APEX_VENVS_DIR", dir)

	got, err := PythonExeForProfile("standard")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != pyExe {
		t.Errorf("got %q, want %q", got, pyExe)
	}
}

func TestPythonExeForProfile_MissingVenv(t *testing.T) {
	t.Setenv("APEX_VENVS_DIR", t.TempDir())

	_, err := PythonExeForProfile("standard")
	if err == nil {
		t.Fatal("expected error for missing venv, got nil")
	}
}
