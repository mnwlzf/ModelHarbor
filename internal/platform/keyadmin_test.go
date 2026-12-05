package platform

import "testing"

// validate must normalize the receiver, not a copy: the trimmed name is what
// payload() sends upstream.
func TestKeyPatchValidateTrimsNameForPayload(t *testing.T) {
	name := "  renamed key  "
	patch := KeyPatch{Name: &name}
	if err := patch.validate(); err != nil {
		t.Fatal(err)
	}
	if got := patch.payload()["name"]; got != "renamed key" {
		t.Fatalf("payload name=%v", got)
	}
	status := "paused"
	if err := (&KeyPatch{Status: &status}).validate(); err == nil {
		t.Fatal("invalid status accepted")
	}
}
