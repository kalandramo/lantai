package bootstrap

import (
	"slices"
	"testing"

	"github.com/kalandramo/bald/api"
)

func TestCustomOptionsDeclareAllSharedRuntimeConfigSections(t *testing.T) {
	cases := []struct {
		role     string
		sections []string
	}{
		{string(RoleWorkflowEngine), []string{"db", "feishu", "internal", "nats", "tenant", "temporal", "workflow.engine", "workspace"}},
		{string(RoleChannelGateway), []string{"channel", "db", "deno", "feishu", "internal", "tenant", "workspace"}},
		{string(RoleEgressProxy), []string{"db", "egress", "feishu", "internal", "tenant", "workspace"}},
	}
	for _, tc := range cases {
		t.Run(tc.role, func(t *testing.T) {
			var decl api.Decl
			role, err := ParseRole(tc.role)
			if err != nil {
				t.Fatal(err)
			}
			for _, option := range Options(role) {
				option.Apply(&decl)
			}
			if !decl.StrictContract {
				t.Fatal("custom options must preserve strict config validation")
			}
			if !slices.Equal(decl.BusinessSections, tc.sections) {
				t.Errorf("business sections = %v, want %v", decl.BusinessSections, tc.sections)
			}
		})
	}
}
