package engine

import (
	"errors"
	"testing"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestBrokerFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		command bool
		class   interpreter.ErrorClass
	}{
		{"query transport", errors.New("private transport detail"), false, interpreter.ClassRetryable},
		{"command transport", errors.New("private transport detail"), true, interpreter.ClassOutcomeUnknown},
		{"policy denial", &broker.InvocationError{Class: broker.ErrorPolicyDenied, Code: "denied", Message: "access denied"}, true, interpreter.ClassPolicyDenied},
		{"invalid error", &broker.InvocationError{Class: "invalid", Code: "bad"}, true, interpreter.ClassOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := brokerFailure(tc.err, tc.command, "fetch")
			if got.Class != tc.class || got.NodeID != "fetch" {
				t.Fatalf("unexpected failure: %+v", got)
			}
			if got.Message == "private transport detail" {
				t.Fatal("transport details leaked")
			}
		})
	}
}
