package pool

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakePrimingProvider returns a deterministic priming string per Key,
// records invocations, and can fail on demand.
type fakePrimingProvider struct {
	calls    int
	keys     []Key
	primings []string
	err      error
}

func (p *fakePrimingProvider) Priming(_ context.Context, key Key) (string, error) {
	p.calls++
	p.keys = append(p.keys, key)
	if p.err != nil {
		return "", p.err
	}
	out := "PRIME(" + key.String() + ")"
	p.primings = append(p.primings, out)
	return out, nil
}

// TestManager_PrimingThreadedToSpawner_FirstWarm guards the basic threading:
// when Priming is configured the Manager must compute a priming string and
// hand it to Spawner.Spawn via SpawnHints on the initial GetOrWarm.
func TestManager_PrimingThreadedToSpawner_FirstWarm(t *testing.T) {
	sp := newFakeSpawner()
	pp := &fakePrimingProvider{}
	cfg := testConfig()
	cfg.Priming = pp
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 42, Phase: PhaseQA}
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("GetOrWarm: %v", err)
	}
	if got, want := pp.calls, 1; got != want {
		t.Fatalf("Priming calls = %d, want %d", got, want)
	}
	if got := sp.callCount(); got != 1 {
		t.Fatalf("Spawn called %d times, want 1", got)
	}
	if got, want := sp.hintsAt(0).PrimingPrompt, "PRIME(o/r#42/qa)"; got != want {
		t.Errorf("Spawn hint.PrimingPrompt = %q, want %q", got, want)
	}
}

// TestManager_PrimingProviderNil_NoHints guards the default behavior: when
// no Priming is configured, the Manager must pass an empty SpawnHints, and
// the Spawner must receive PrimingPrompt="" — identical to pre-#646.
func TestManager_PrimingProviderNil_NoHints(t *testing.T) {
	sp := newFakeSpawner()
	cfg := testConfig() // Priming is nil
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("GetOrWarm: %v", err)
	}
	if got := sp.hintsAt(0).PrimingPrompt; got != "" {
		t.Errorf("PrimingPrompt with nil Priming = %q, want empty", got)
	}
}

// TestManager_PrimingError_FallsBackToEmpty guards the best-effort policy:
// a Priming error must NOT block Spawn; the Spawner gets an empty hint and
// the dispatch proceeds as if no priming was configured.
func TestManager_PrimingError_FallsBackToEmpty(t *testing.T) {
	sp := newFakeSpawner()
	pp := &fakePrimingProvider{err: errors.New("api 503")}
	cfg := testConfig()
	cfg.Priming = pp
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("GetOrWarm must not error on priming failure, got %v", err)
	}
	if got := sp.callCount(); got != 1 {
		t.Errorf("Spawn must still run on priming error, got %d calls", got)
	}
	if got := sp.hintsAt(0).PrimingPrompt; got != "" {
		t.Errorf("PrimingPrompt on Priming error = %q, want empty", got)
	}
}

// TestManager_PrimingRecomputedOnRespawn guards the #646 core invariant:
// when a pool process is destroyed and a fresh one is spawned for the same
// Key, the Manager must re-invoke Priming so the new process gets a fresh
// snapshot. This is the "2 process boundary crossing" check from the DoD —
// without it, max-process-age rotation and crash respawn would drop thread
// context, which is the exact bug #646 fixes.
func TestManager_PrimingRecomputedOnRespawn(t *testing.T) {
	sp := newFakeSpawner()
	pp := &fakePrimingProvider{}
	cfg := testConfig()
	cfg.Priming = pp
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	key := Key{Owner: "o", Repo: "r", IssueNumber: 42, Phase: PhaseQA}

	// Spawn #1: initial warm.
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("first GetOrWarm: %v", err)
	}
	if got := pp.calls; got != 1 {
		t.Fatalf("after first warm: Priming calls = %d, want 1", got)
	}
	if got, want := sp.hintsAt(0).PrimingPrompt, "PRIME(o/r#42/qa)"; got != want {
		t.Fatalf("first spawn priming = %q, want %q", got, want)
	}

	// Destroy → simulate max-process-age rotation / crash / mode-switch.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Destroy(ctx, key, "max-process-age")

	// Spawn #2: respawn for the same key. Manager must re-invoke Priming
	// and the new process must receive the (potentially updated) snapshot.
	if err := m.GetOrWarm(context.Background(), key); err != nil {
		t.Fatalf("second GetOrWarm: %v", err)
	}
	if got, want := pp.calls, 2; got != want {
		t.Errorf("after respawn: Priming calls = %d, want %d (one per spawn)", got, want)
	}
	if got := sp.callCount(); got != 2 {
		t.Errorf("Spawn called %d times across 2 warms, want 2", got)
	}
	if got, want := sp.hintsAt(1).PrimingPrompt, "PRIME(o/r#42/qa)"; got != want {
		t.Errorf("second spawn priming = %q, want %q (must be re-fetched)", got, want)
	}
}

// TestManager_PrimingPerKey guards that priming for one Key does not bleed
// into another. The Manager must call Priming(ctx, key) per Key so each
// pool process sees the snapshot for its own issue.
func TestManager_PrimingPerKey(t *testing.T) {
	sp := newFakeSpawner()
	pp := &fakePrimingProvider{}
	cfg := testConfig()
	cfg.Priming = pp
	m := NewManager(cfg, sp)
	defer m.Close(context.Background())

	keyA := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	keyB := Key{Owner: "o", Repo: "r", IssueNumber: 2, Phase: PhaseQA}

	if err := m.GetOrWarm(context.Background(), keyA); err != nil {
		t.Fatalf("warm A: %v", err)
	}
	if err := m.GetOrWarm(context.Background(), keyB); err != nil {
		t.Fatalf("warm B: %v", err)
	}

	hintA := sp.hintsAt(0).PrimingPrompt
	hintB := sp.hintsAt(1).PrimingPrompt
	if hintA == hintB {
		t.Errorf("priming bled across keys: A=%q B=%q", hintA, hintB)
	}
	if hintA != "PRIME(o/r#1/qa)" {
		t.Errorf("A priming = %q, want PRIME(o/r#1/qa)", hintA)
	}
	if hintB != "PRIME(o/r#2/qa)" {
		t.Errorf("B priming = %q, want PRIME(o/r#2/qa)", hintB)
	}
}
