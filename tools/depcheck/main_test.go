package main

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBootstrapSubpackagesShareNarrowExternalRule(t *testing.T) {
	for _, path := range []string{
		modulePrefix + "bootstrap",
		modulePrefix + "bootstrap/seed",
		modulePrefix + "bootstrap/generated/deep",
	} {
		domain, ok := domainOf(path)
		if !ok || domain != "bootstrap" {
			t.Fatalf("domainOf(%q) = %q, %v; want bootstrap, true", path, domain, ok)
		}
	}
}

func TestBootstrapExternalConstraintAllowsBaldCapabilities(t *testing.T) {
	raw, err := os.ReadFile("depmatrix.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var matrix matrixFile
	if err := yaml.Unmarshal(raw, &matrix); err != nil {
		t.Fatal(err)
	}
	constraint := matrix.ExternalConstraints["bootstrap"]
	if !externalImportAllowed(constraint, "github.com/kalandramo/bald/new/future-capability") {
		t.Fatal("bootstrap should allow bald capabilities under the approved policy")
	}
	if externalImportAllowed(constraint, "github.com/other/module") {
		t.Fatal("bootstrap policy should only govern the configured bald prefix")
	}
	execConstraint := matrix.ExternalConstraints["execctx"]
	if externalImportAllowed(execConstraint, "github.com/kalandramo/bald/pkg/appkit") {
		t.Fatal("bootstrap authorization must not expand execctx imports")
	}
	if !externalImportAllowed(execConstraint, "github.com/kalandramo/bald/pkg/contextx") {
		t.Fatal("execctx should retain its existing contextx import")
	}
}
