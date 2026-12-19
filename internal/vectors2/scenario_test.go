package vectors2

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const dir = "../../testdata/vectors"

// TestVectorsMatch regenerates every version 2 file and compares it byte
// for byte with the one checked in, and refuses a checked-in -v2 file
// nothing generates. Generate itself fails on the first expectation of a
// case that does not hold.
func TestVectorsMatch(t *testing.T) {
	files, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		have, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v (run: GOWORK=off go run ./cmd/vectors)", name, err)
			continue
		}
		if !bytes.Equal(have, want) {
			t.Errorf("%s differs from what the codec generates", name)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		// authz-v2.json is internal/authzvectors' file.
		if _, ok := files[e.Name()]; !ok && strings.HasSuffix(e.Name(), "-v2.json") && e.Name() != "authz-v2.json" {
			t.Errorf("%s is checked in but nothing generates it", e.Name())
		}
	}
	again, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	for name := range files {
		if !bytes.Equal(files[name], again[name]) {
			t.Errorf("%s is not the same on a second run", name)
		}
	}
}
