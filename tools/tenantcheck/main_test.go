package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsWhitelistedIsScopedToApprovedQuery(t *testing.T) {
	cases := []struct {
		path string
		name string
		want bool
	}{
		{path: "internal/workflow/store/queries/tasks.sql", name: "ClaimTasks", want: true},
		{path: "internal/platform/scheduler.sql", name: "CheckSchedulerSchema", want: true},
		{path: "internal/platform/scheduler.sql", name: "ListActiveSchedulerTenants", want: true},
		{path: "internal/platform/scheduler.sql", name: "OtherQuery", want: false},
		{path: "internal/platform/other.sql", name: "ListActiveSchedulerTenants", want: false},
	}
	for _, tc := range cases {
		if got := isWhitelisted(tc.path, tc.name); got != tc.want {
			t.Errorf("isWhitelisted(%q, %q) = %t, want %t", tc.path, tc.name, got, tc.want)
		}
	}
}

func TestCTEWithoutTenantCannotBypassCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsafe.sql")
	sql := "-- name: ReadGlobal :one\nWITH all_rows AS (SELECT secret FROM business) SELECT * FROM all_rows;\n"
	if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	violations, err := checkFile(path)
	if err != nil || violations != 1 {
		t.Fatalf("CTE check: violations=%d err=%v", violations, err)
	}
}
