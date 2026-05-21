package pool

import "testing"

func TestPhase_String(t *testing.T) {
	cases := []struct {
		p    Phase
		want string
	}{
		{PhaseQA, "qa"},
		{PhaseReview, "review"},
		{Phase(0), "unknown"},
		{Phase(99), "unknown"},
	}
	for _, c := range cases {
		if got := c.p.String(); got != c.want {
			t.Errorf("Phase(%d).String() = %q, want %q", c.p, got, c.want)
		}
	}
}

func TestKey_String(t *testing.T) {
	k := Key{Owner: "rengotaku", Repo: "symphony", IssueNumber: 220, Phase: PhaseQA}
	if got, want := k.String(), "rengotaku/symphony#220/qa"; got != want {
		t.Errorf("Key.String() = %q, want %q", got, want)
	}
	k2 := Key{Owner: "acme", Repo: "tool", IssueNumber: 1, Phase: PhaseReview}
	if got, want := k2.String(), "acme/tool#1/review"; got != want {
		t.Errorf("Key.String() = %q, want %q", got, want)
	}
}

func TestKey_Equality(t *testing.T) {
	a := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	b := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	c := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseReview}
	if a != b {
		t.Errorf("identical keys not equal: %v vs %v", a, b)
	}
	if a == c {
		t.Errorf("keys with different phase should not be equal: %v vs %v", a, c)
	}

	m := map[Key]int{a: 1}
	if _, ok := m[b]; !ok {
		t.Errorf("Key should be usable as a map key (lookup failed)")
	}
	if _, ok := m[c]; ok {
		t.Errorf("different-phase key should not collide in map")
	}
}
