// Command vectors writes the golden vectors under testdata/vectors, or with
// -check compares them byte for byte and writes nothing (bcommon devkit's
// vectors runner over this repository's generators).
//
//	GOWORK=off go run ./cmd/vectors            # write
//	GOWORK=off go run ./cmd/vectors -check     # compare, write nothing
//
// The -v2 files are the version 2 contract's. The -v1 files are those of the
// version 1 code that still builds from this module (internal/borgrec1 and
// its users); they leave with it.
package main

import (
	"os"

	devvectors "github.com/lightwebinc/bcommon/devkit/vectors"

	"github.com/lightwebinc/borg/internal/authzvectors"
	"github.com/lightwebinc/borg/internal/vectors"
	"github.com/lightwebinc/borg/internal/vectors2"
)

func main() {
	files, err := vectors.Generate()
	if err == nil {
		var v2 map[string][]byte
		if v2, err = vectors2.Generate(); err == nil {
			for name, b := range v2 {
				files[name] = b
			}
		}
	}
	if err == nil {
		var az map[string][]byte
		if az, err = authzvectors.Generate(); err == nil {
			for name, b := range az {
				files[name] = b
			}
		}
	}
	os.Exit(devvectors.Main(os.Args[1:], files, err, devvectors.Options{}, os.Stderr))
}
