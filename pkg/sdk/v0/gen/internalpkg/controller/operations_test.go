package controller

import (
	"strings"
	"testing"

	. "github.com/dave/jennifer/jen"
)

// TestReconcileOperationReturnsComplete covers a new handler scaffold.
// The scaffold finishes the pass.
func TestReconcileOperationReturnsComplete(t *testing.T) {
	// render one scaffold
	f := NewFile("widget")
	f.ImportAlias("github.com/threeport/threeport/pkg/controller/v0", "controller")
	f.Add(reconcileOperation(
		"v0WidgetCreated",
		Line().Id("r").Op("*").Id("Reconciler"),
		Line().Id("widget").Op("*").Id("Widget"),
		Line().Id("log").Op("*").Id("Logger"),
		Line(),
	))
	var buf strings.Builder
	if err := f.Render(&buf); err != nil {
		t.Fatalf("render scaffold: %v", err)
	}
	got := buf.String()

	// check the scaffold finishes
	if !strings.Contains(got, ") (int64, error) {") {
		t.Fatalf("scaffold return:\n%s", got)
	}
	if !strings.Contains(got, "return controller.Complete()") {
		t.Fatalf("scaffold body:\n%s", got)
	}
}
