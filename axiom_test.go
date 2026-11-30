package axiom_test

import (
	"testing"

	_ "github.com/rynvaro/axiom"
)

// TestPackageImports is a smoke test verifying that the root package
// compiles and can be imported by an external consumer. Kernel behavior
// is covered by the tests added with each implementation issue, starting
// with issue #4.
func TestPackageImports(t *testing.T) {
	t.Log("axiom package imports successfully")
}
