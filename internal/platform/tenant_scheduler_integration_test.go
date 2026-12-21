//go:build integration

package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNextSchedulerTenantWeightedRoundRobinConcurrent(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required for scheduler integration tests")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	isolateSchedulerTenants(t, pool)
	tenantA, tenantB, suspended := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	if _, err := pool.Exec(ctx,
		"INSERT INTO cp.tenants (tenant_id, name, status, scheduler_weight, created_at) VALUES "+
			"($1::uuid, 'scheduler-it-a', 'active', 5, $4), "+
			"($2::uuid, 'scheduler-it-b', 'active', 2, $4), "+
			"($3::uuid, 'scheduler-it-suspended', 'suspended', 1000, $4)",
		tenantA, tenantB, suspended, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM cp.tenants WHERE tenant_id IN ($1::uuid, $2::uuid, $3::uuid)", tenantA, tenantB, suspended)
	})
	if _, err := pool.Exec(ctx, "UPDATE cp.tenants SET scheduler_current_weight = 0"); err != nil {
		t.Fatal(err)
	}

	var activeWeights []schedulerTenant
	rows, err := pool.Query(ctx, "SELECT tenant_id::text, scheduler_weight, scheduler_current_weight FROM cp.tenants WHERE status = 'active' ORDER BY tenant_id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var tenant schedulerTenant
		if err := rows.Scan(&tenant.ID, &tenant.Weight, &tenant.CurrentWeight); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		activeWeights = append(activeWeights, tenant)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()

	const callsPerWorker = 100
	const workers = 6
	counts := make(map[string]int)
	var countsMu sync.Mutex
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make(map[string]int, len(activeWeights))
			for i := 0; i < callsPerWorker; i++ {
				id, err := NextSchedulerTenant(ctx, pool)
				if err != nil {
					errCh <- err
					return
				}
				local[id]++
			}
			countsMu.Lock()
			for id, count := range local {
				counts[id] += count
			}
			countsMu.Unlock()
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	totalWeight := sumWeights(activeWeights)
	for _, tenant := range activeWeights {
		want := float64(callsPerWorker*workers) * float64(tenant.Weight)
		want /= float64(totalWeight)
		if math.Abs(float64(counts[tenant.ID])-want) > 1 {
			t.Errorf("tenant %s selected %d times, weighted target %.2f", tenant.ID, counts[tenant.ID], want)
		}
	}
	if counts[suspended] != 0 {
		t.Fatalf("suspended tenant was selected %d times", counts[suspended])
	}
	if len(counts) != len(activeWeights) {
		t.Fatalf("selected %d tenants, active tenant count is %d; counts=%v", len(counts), len(activeWeights), counts)
	}
}

func sumWeights(tenants []schedulerTenant) int64 {
	var total int64
	for _, tenant := range tenants {
		total += tenant.Weight
	}
	return total
}

func integrationUUID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	encoded := hex.EncodeToString(raw[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", encoded[:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:])
}

// A nontransactional sequence makes the trigger fail on the second row write,
// regardless of planner order. The first write must be rolled back as well.
func TestSchedulerSelectionFailureRollsBackEveryWeight(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	isolateSchedulerTenants(t, pool)
	if _, err := NextSchedulerTenant(ctx, pool); !errors.Is(err, ErrNoActiveSchedulerTenants) {
		t.Fatalf("empty selection: %v", err)
	}
	a, b := integrationUUID(t), integrationUUID(t)
	if a > b {
		a, b = b, a
	}
	suffix := "scheduler_rollback_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, statement := range []string{"DROP TRIGGER IF EXISTS " + suffix + " ON cp.tenants", "DROP FUNCTION IF EXISTS cp." + suffix + "()", "DROP SEQUENCE IF EXISTS cp." + suffix} {
			if _, err := pool.Exec(cleanup, statement); err != nil {
				t.Error(err)
			}
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id IN ($1::uuid,$2::uuid)", a, b); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{a, b} {
		if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'selection-rollback','active',1,now())", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, "CREATE SEQUENCE cp."+suffix); err != nil {
		t.Fatal(err)
	}
	function := fmt.Sprintf("CREATE FUNCTION cp.%s() RETURNS trigger AS $$ BEGIN IF nextval('cp.%s') = 2 THEN RAISE EXCEPTION 'injected scheduler update failure'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql", suffix, suffix)
	if _, err := pool.Exec(ctx, function); err != nil {
		t.Fatal(err)
	}
	trigger := fmt.Sprintf("CREATE TRIGGER %s BEFORE UPDATE OF scheduler_current_weight ON cp.tenants FOR EACH ROW EXECUTE FUNCTION cp.%s()", suffix, suffix)
	if _, err := pool.Exec(ctx, trigger); err != nil {
		t.Fatal(err)
	}
	if _, err := NextSchedulerTenant(ctx, pool); err == nil {
		t.Fatal("injected update failure was ignored")
	}
	var writes int
	if err := pool.QueryRow(ctx, "SELECT last_value FROM cp."+suffix).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 2 {
		t.Fatalf("failure was not injected after first row update: %d", writes)
	}
	for _, id := range []string{a, b} {
		var weight int64
		if err := pool.QueryRow(ctx, "SELECT scheduler_current_weight FROM cp.tenants WHERE tenant_id=$1", id).Scan(&weight); err != nil {
			t.Fatal(err)
		}
		if weight != 0 {
			t.Fatalf("tenant %s retained partially committed weight %d", id, weight)
		}
	}
	if _, err := pool.Exec(ctx, "DROP TRIGGER "+suffix+" ON cp.tenants"); err != nil {
		t.Fatal(err)
	}
	selected, err := NextSchedulerTenant(ctx, pool)
	if err != nil || selected != a {
		t.Fatalf("retry after rollback: selected=%s expected=%s err=%v", selected, a, err)
	}
	selected, err = NextSchedulerTenant(ctx, pool)
	if err != nil || selected != b {
		t.Fatalf("rotation after recovery: selected=%s expected=%s err=%v", selected, b, err)
	}
}

func TestSchedulerSQLMatchesReferenceSequenceAndState(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	isolateSchedulerTenants(t, pool)
	tenants := []schedulerTenant{{ID: integrationUUID(t), Weight: 5, CurrentWeight: 10}, {ID: integrationUUID(t), Weight: 2, CurrentWeight: -4}, {ID: integrationUUID(t), Weight: 1, CurrentWeight: -6}}
	slices.SortFunc(tenants, func(a, b schedulerTenant) int { return strings.Compare(a.ID, b.ID) })
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, tenant := range tenants {
			if _, err := pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id=$1", tenant.ID); err != nil {
				t.Error(err)
			}
		}
	})
	for _, tenant := range tenants {
		if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,scheduler_current_weight,created_at) VALUES ($1,'reference','active',$2,$3,now())", tenant.ID, tenant.Weight, tenant.CurrentWeight); err != nil {
			t.Fatal(err)
		}
	}
	for step := range 128 {
		expected, next, err := chooseSmoothWeightedTenant(tenants)
		if err != nil {
			t.Fatal(err)
		}
		tenants = next
		actual, err := NextSchedulerTenant(ctx, pool)
		if err != nil || actual != expected {
			t.Fatalf("selection %d actual=%s expected=%s err=%v", step, actual, expected, err)
		}
	}
	for _, tenant := range tenants {
		var weight int64
		if err := pool.QueryRow(ctx, "SELECT scheduler_current_weight FROM cp.tenants WHERE tenant_id=$1", tenant.ID).Scan(&weight); err != nil {
			t.Fatal(err)
		}
		if weight != tenant.CurrentWeight {
			t.Fatalf("persisted tenant %s weight=%d expected=%d", tenant.ID, weight, tenant.CurrentWeight)
		}
	}
}

type schedulerTenantSnapshot struct {
	ID            string
	Status        string
	CurrentWeight int64
}

// isolateSchedulerTenants makes global cross-tenant scheduler tests independent
// of fixtures left by other integration tests and restores their exact state.
func isolateSchedulerTenants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	rows, err := pool.Query(ctx, "SELECT tenant_id::text, status, scheduler_current_weight FROM cp.tenants ORDER BY tenant_id")
	if err != nil {
		t.Fatalf("snapshot scheduler tenants: %v", err)
	}
	var snapshot []schedulerTenantSnapshot
	for rows.Next() {
		var tenant schedulerTenantSnapshot
		if err := rows.Scan(&tenant.ID, &tenant.Status, &tenant.CurrentWeight); err != nil {
			rows.Close()
			t.Fatalf("scan scheduler tenant snapshot: %v", err)
		}
		snapshot = append(snapshot, tenant)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("read scheduler tenant snapshot: %v", err)
	}
	rows.Close()
	if _, err := pool.Exec(ctx, "UPDATE cp.tenants SET status='suspended' WHERE status='active'"); err != nil {
		t.Fatalf("suspend scheduler tenant fixtures: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, tenant := range snapshot {
			if _, err := pool.Exec(cleanup, "UPDATE cp.tenants SET status=$2 WHERE tenant_id=$1::uuid", tenant.ID, tenant.Status); err != nil {
				t.Errorf("restore scheduler tenant %s status: %v", tenant.ID, err)
			}
		}
		for _, tenant := range snapshot {
			if _, err := pool.Exec(cleanup, "UPDATE cp.tenants SET scheduler_current_weight=$2 WHERE tenant_id=$1::uuid", tenant.ID, tenant.CurrentWeight); err != nil {
				t.Errorf("restore scheduler tenant %s weight: %v", tenant.ID, err)
			}
		}
	})
}
