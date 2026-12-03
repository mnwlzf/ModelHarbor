package main

import "testing"

func TestKnownDefectRegressions(t *testing.T) {
	if !run() {
		t.Fatal("one or more adversarial contract checks failed")
	}
}
