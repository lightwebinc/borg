package authzvectors

import (
	"bytes"
	"os"
	"testing"
)

// TestMatch regenerates authz-v2.json and compares it with the file
// checked in, twice, so the generator is reproducible.
func TestMatch(t *testing.T) {
	a, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	have, err := os.ReadFile("../../testdata/vectors/authz-v2.json")
	if err != nil {
		t.Fatalf("%v (run: GOWORK=off go run ./cmd/vectors)", err)
	}
	if !bytes.Equal(a["authz-v2.json"], have) || !bytes.Equal(a["authz-v2.json"], b["authz-v2.json"]) {
		t.Fatal("authz-v2.json differs from what the generator writes")
	}
}
