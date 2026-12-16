package platform

import (
	"slices"
	"testing"
)

func TestChooseSmoothWeightedTenant(t *testing.T) {
	tenants := []schedulerTenant{{ID: "a", Weight: 5}, {ID: "b", Weight: 1}}
	counts := map[string]int{}
	for i := 0; i < 600; i++ {
		selected, next, err := chooseSmoothWeightedTenant(tenants)
		if err != nil {
			t.Fatal(err)
		}
		counts[selected]++
		tenants = next
	}
	if counts["a"] != 500 || counts["b"] != 100 {
		t.Fatalf("weighted distribution = %#v, want a=500 b=100", counts)
	}
}

func TestChooseSmoothWeightedTenantPersistsPerTenantState(t *testing.T) {
	selected, next, err := chooseSmoothWeightedTenant([]schedulerTenant{{ID: "active", Weight: 2, CurrentWeight: 9}})
	if err != nil {
		t.Fatal(err)
	}
	if selected != "active" {
		t.Fatalf("selected tenant %q, want active", selected)
	}
	if next[0].CurrentWeight != 9 {
		t.Fatalf("persisted current weight = %d, want 9", next[0].CurrentWeight)
	}
	if _, _, err := chooseSmoothWeightedTenant([]schedulerTenant{{ID: "invalid", Weight: 0}}); err == nil {
		t.Fatal("zero weight was accepted")
	}
}

func TestChooseSmoothWeightedTenantReservationMatchesIndividualTurns(t *testing.T) {
	initial := []schedulerTenant{{ID: "a", Weight: 7, CurrentWeight: 4}, {ID: "b", Weight: 2, CurrentWeight: -3}, {ID: "c", Weight: 1, CurrentWeight: 0}}
	individually := slices.Clone(initial)
	reserved := slices.Clone(initial)
	want := make([]string, 64)
	for i := range want {
		selected, next, err := chooseSmoothWeightedTenant(individually)
		if err != nil {
			t.Fatal(err)
		}
		want[i] = selected
		individually = next
	}
	got := make([]string, 0, len(want))
	for range len(want) {
		selected, next, err := chooseSmoothWeightedTenant(reserved)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, selected)
		reserved = next
	}
	if !slices.Equal(got, want) {
		t.Fatalf("reserved sequence differs: got %v want %v", got, want)
	}
	if !slices.Equal(reserved, individually) {
		t.Fatalf("reserved state differs: got %v want %v", reserved, individually)
	}
}

func TestSchedulerReservationRejectsInvalidBounds(t *testing.T) {
	for _, count := range []int{-1, 0, 1025} {
		if _, err := NextSchedulerTenants(t.Context(), nil, count); err == nil {
			t.Fatalf("reservation size %d accepted", count)
		}
	}
}
