package controller

import "testing"

// TestReconciledObjectHasName_Definition covers an object that embeds a definition.
func TestReconciledObjectHasName_Definition(t *testing.T) {
	// a definition embed promotes a name
	if !reconciledObjectHasName(nil, []string{"Common", "Definition", "Reconciliation"}) {
		t.Fatal("definition embed should count as a name")
	}
}

// TestReconciledObjectHasName_Instance covers an object that embeds an instance.
func TestReconciledObjectHasName_Instance(t *testing.T) {
	// an instance embed promotes a name
	if !reconciledObjectHasName(nil, []string{"Instance"}) {
		t.Fatal("instance embed should count as a name")
	}
}

// TestReconciledObjectHasName_DeclaredField covers a name field on the object.
func TestReconciledObjectHasName_DeclaredField(t *testing.T) {
	// a declared Name field counts without an embed
	tags := map[string]map[string]string{"Name": {}}
	if !reconciledObjectHasName(tags, nil) {
		t.Fatal("declared Name should count")
	}
}

// TestReconciledObjectHasName_IdOnly covers an object addressed by id.
func TestReconciledObjectHasName_IdOnly(t *testing.T) {
	// common and reconciliation do not promote a name
	if reconciledObjectHasName(nil, []string{"Common", "Reconciliation"}) {
		t.Fatal("id-only object should not count as a name")
	}
}
