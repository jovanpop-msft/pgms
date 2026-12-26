package topology

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDeriveRelationshipsPreservesUnknownPeersAndDuplicateApplications(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Nodes: []Node{{ID: "primary", Label: "Primary", Role: RolePrimary}, {ID: "standby-a", Label: "Standby A", Role: RoleStandby}, {ID: "standby-b", Label: "Standby B", Role: RoleStandby}},
		Senders: []SenderObservation{
			{ObserverID: "primary", PID: 11, BackendStart: at, SampledAt: at, ApplicationName: "duplicate", SlotName: "physical_a", SlotType: "physical", SyncState: "sync"},
			{ObserverID: "primary", PID: 12, BackendStart: at.Add(time.Second), SampledAt: at, ApplicationName: "duplicate", SlotName: "physical_b", SlotType: "physical", SyncState: "async"},
			{ObserverID: "standby-a", PID: 13, BackendStart: at, SampledAt: at, ApplicationName: "cascade", SlotType: "physical"},
			{ObserverID: "primary", PID: 14, BackendStart: at, SampledAt: at, ApplicationName: "subscriber", SlotName: "logical_slot", SlotType: "logical"},
		},
		Receivers:     []ReceiverObservation{{ObserverID: "standby-a", PID: 21, SampledAt: at, SenderHost: "db.example", SenderPort: 5432, ReceiveTimeline: 1, ReceivedTimeline: 1}},
		Subscriptions: []SubscriptionObservation{{ObserverID: "subscriber", Name: "sub", Database: "app", SlotName: "logical_slot", SampledAt: at, Enabled: true}},
	}
	s.DeriveRelationships()
	if len(s.Relationships) != 6 {
		t.Fatalf("relationships=%d want sender rows + receiver + subscription=6", len(s.Relationships))
	}
	seen := map[string]bool{}
	for _, e := range s.Relationships {
		if e.Confidence != Confirmed && e.Confidence != Inferred {
			t.Errorf("confidence=%s", e.Confidence)
		}
		if e.Sender != nil && e.Confidence == Confirmed && !strings.HasPrefix(e.ToID, "unknown:") {
			t.Errorf("sender observation was merged into registered node: %+v", e)
		}
		if e.Receiver != nil && e.Confidence == Confirmed && !strings.HasPrefix(e.FromID, "unknown:") {
			t.Errorf("unmatched receiver upstream acquired an identity: %+v", e)
		}
		if seen[e.ID] {
			t.Errorf("duplicate edge ID %q", e.ID)
		}
		seen[e.ID] = true
	}
	if s.Relationships[0].ToID == s.Relationships[1].ToID {
		t.Fatal("duplicate application names merged distinct sender sessions")
	}
	if s.Relationships[3].Kind != Logical {
		t.Fatalf("logical sender kind=%s", s.Relationships[3].Kind)
	}
	if s.Relationships[4].Kind != Physical || s.Relationships[5].Kind != Logical {
		t.Fatal("receiver/subscription relationship kinds were not preserved")
	}
}

func TestCanonicalEndpointIsOnlyNormalizedEvidence(t *testing.T) {
	if got := CanonicalEndpoint("[2001:DB8::1]", 5432); got.String() != "[2001:db8::1]:5432" {
		t.Fatalf("IPv6 endpoint=%q", got.String())
	}
	if got := CanonicalEndpoint("DB.EXAMPLE.", 5432); got.String() != "db.example:5432" {
		t.Fatalf("DNS endpoint=%q", got.String())
	}
}

func TestStaleAndSuccessfulEmptyAreDifferent(t *testing.T) {
	old := Snapshot{Relationships: []Relationship{{ID: "edge", FromID: "primary", ToID: "unknown:peer", Kind: Physical, Confidence: Confirmed, State: LinkUnresolved, FirstSeen: time.Unix(1, 0), LastSeen: time.Unix(1, 0)}}}
	failed := Snapshot{Nodes: []Node{{ID: "primary", Results: map[Family]FamilyResult{FamilySenders: {State: ResultFailed}}}}}
	got := MarkUnobservedAsStale(old, failed)
	if len(got.Relationships) != 1 || got.Relationships[0].State != LinkStale || got.Relationships[0].Confidence != Stale {
		t.Fatalf("failed read did not preserve stale edge: %+v", got.Relationships)
	}
	empty := Snapshot{Nodes: []Node{{ID: "primary", Results: map[Family]FamilyResult{FamilySenders: {State: ResultNoRows}}}}}
	got = MarkUnobservedAsStale(old, empty)
	if len(got.Relationships) != 1 || got.Relationships[0].State != LinkStale || !strings.Contains(got.Relationships[0].Evidence[len(got.Relationships[0].Evidence)-1], "latest successful sample") {
		t.Fatalf("successful empty read did not preserve last-seen evidence: %+v", got.Relationships)
	}
}

func TestStaleTransitionHasTimestampAndDoesNotMutateHistory(t *testing.T) {
	seenAt := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	staleAt := seenAt.Add(time.Minute)
	old := Snapshot{Relationships: []Relationship{{ID: "edge", FromID: "primary", ToID: "standby", Kind: Physical,
		Confidence: Inferred, State: LinkCurrent, FirstSeen: seenAt, LastSeen: seenAt, Evidence: []string{"sender slot match"}}}}
	current := Snapshot{CompletedAt: staleAt, Nodes: []Node{{ID: "primary", Results: map[Family]FamilyResult{
		FamilySenders: {State: ResultNoRows},
	}}}}
	got := MarkUnobservedAsStale(old, current)
	if len(got.Relationships) != 1 {
		t.Fatalf("relationships=%d, want one historical edge", len(got.Relationships))
	}
	stale := got.Relationships[0]
	if stale.State != LinkStale || stale.Confidence != Stale || !stale.StaleAt.Equal(staleAt) {
		t.Fatalf("stale relationship lacks explicit transition time/state: %+v", stale)
	}
	if !stale.LastSeen.Equal(seenAt) || !stale.FirstSeen.Equal(seenAt) {
		t.Fatalf("staling rewrote observation times: first=%s last=%s", stale.FirstSeen, stale.LastSeen)
	}
	if old.Relationships[0].State != LinkCurrent || len(old.Relationships[0].Evidence) != 1 {
		t.Fatalf("historical source snapshot was mutated: %+v", old.Relationships[0])
	}
	again := MarkUnobservedAsStale(got, Snapshot{CompletedAt: staleAt.Add(time.Minute)})
	if len(again.Relationships) != 1 || !again.Relationships[0].StaleAt.Equal(staleAt) || len(again.Relationships[0].Evidence) != len(stale.Evidence) {
		t.Fatalf("stale history duplicated or timestamp moved on refresh: %+v", again.Relationships)
	}
}

func TestCyclesAndContradictoryRoleObservationsRemainSeparate(t *testing.T) {
	at := time.Unix(42, 0)
	s := Snapshot{
		Nodes:     []Node{{ID: "a", Route: "a:5432", Role: RolePrimary, RoleSampledAt: at}, {ID: "b", Route: "b:5432", Role: RolePrimary, RoleSampledAt: at.Add(time.Second)}},
		Senders:   []SenderObservation{{ObserverID: "a", PID: 1, BackendStart: at, SampledAt: at}, {ObserverID: "b", PID: 2, BackendStart: at, SampledAt: at}},
		Receivers: []ReceiverObservation{{ObserverID: "a", PID: 3, SenderHost: "b", SenderPort: 5432, SampledAt: at}, {ObserverID: "b", PID: 4, SenderHost: "a", SenderPort: 5432, SampledAt: at}},
	}
	s.DeriveRelationships()
	if len(s.Relationships) != 4 {
		t.Fatalf("cycle/conflict edges lost: %+v", s.Relationships)
	}
	if s.Relationships[2].FromID != "b" || s.Relationships[2].ToID != "a" || s.Relationships[3].FromID != "a" || s.Relationships[3].ToID != "b" {
		t.Fatalf("reciprocal inferred cycle was collapsed: %+v", s.Relationships[2:])
	}
	if s.Relationships[0].FromID == s.Relationships[1].FromID {
		t.Fatal("contradictory observations were coalesced")
	}
}

func TestInferenceIsConservativeForRoutesAndLogicalSlots(t *testing.T) {
	at := time.Unix(100, 0)
	s := Snapshot{Nodes: []Node{{ID: "publisher", Route: "pub:5432"}, {ID: "standby", Route: "standby:5432"}, {ID: "sub-a", Route: "sub-a:5432"}}, Receivers: []ReceiverObservation{{ObserverID: "standby", PID: 1, SampledAt: at, SenderHost: "pub", SenderPort: 5432}}, Senders: []SenderObservation{{ObserverID: "publisher", PID: 2, BackendStart: at, SampledAt: at, SlotName: "logical_slot", SlotType: "logical"}}, Subscriptions: []SubscriptionObservation{{ObserverID: "sub-a", Name: "a", SlotName: "logical_slot", Enabled: true}}}
	s.DeriveRelationships()
	var route, logical *Relationship
	for i := range s.Relationships {
		e := &s.Relationships[i]
		if e.Receiver != nil {
			route = e
		}
		if e.Sender != nil {
			logical = e
		}
	}
	if route == nil || route.Confidence != Inferred || route.State != LinkCurrent || route.FromID != "publisher" {
		t.Fatalf("unique route=%+v", route)
	}
	if logical == nil || logical.Confidence != Inferred || logical.State != LinkCurrent || logical.ToID != "sub-a" {
		t.Fatalf("unique logical match=%+v", logical)
	}
	s.Nodes = append(s.Nodes, Node{ID: "publisher-alias", Route: "pub:5432"})
	s.DeriveRelationships()
	for _, e := range s.Relationships {
		if e.Receiver != nil && (e.Confidence != Confirmed || len(e.Candidates) != 2 || !strings.HasPrefix(e.FromID, "unknown:")) {
			t.Fatalf("ambiguous endpoint collapsed: %+v", e)
		}
	}
}

func TestPhysicalSlotCorrelationInfersOnlyUniqueStreamingPeer(t *testing.T) {
	at := time.Unix(200, 0)
	s := Snapshot{
		Nodes:     []Node{{ID: "primary"}, {ID: "standby"}},
		Senders:   []SenderObservation{{ObserverID: "primary", PID: 10, BackendStart: at, SampledAt: at, SlotName: "physical_slot", SlotType: "physical"}},
		Receivers: []ReceiverObservation{{ObserverID: "standby", PID: 20, SampledAt: at, Status: "streaming", SenderHost: "internal-primary", SenderPort: 5432, SlotName: "physical_slot"}},
	}
	s.DeriveRelationships()
	if len(s.Relationships) != 1 {
		t.Fatalf("correlated sender/receiver observations were not coalesced: %+v", s.Relationships)
	}
	for _, edge := range s.Relationships {
		if edge.Sender == nil || edge.Receiver == nil {
			t.Fatalf("coalesced link lost observation provenance: %+v", edge)
		}
		if edge.Confidence != Inferred || edge.State != LinkCurrent || edge.FromID != "primary" || edge.ToID != "standby" {
			t.Fatalf("unique physical slot was not conservatively inferred: %+v", edge)
		}
		if !strings.Contains(strings.Join(edge.Evidence, " "), "slot matches one registered") {
			t.Fatalf("slot provenance missing: %+v", edge.Evidence)
		}
	}

	s.Nodes = append(s.Nodes, Node{ID: "other-standby"})
	s.Receivers = append(s.Receivers, ReceiverObservation{ObserverID: "other-standby", PID: 21, SampledAt: at, Status: "streaming", SlotName: "physical_slot"})
	s.DeriveRelationships()
	for _, edge := range s.Relationships {
		if edge.Sender != nil && (edge.Confidence != Confirmed || len(edge.Candidates) != 2 || !strings.HasPrefix(edge.ToID, "unknown:")) {
			t.Fatalf("ambiguous receiver candidates were promoted: %+v", edge)
		}
	}
}

func TestPhysicalSlotCorrelationRequiresStreamingAndPhysicalMetadata(t *testing.T) {
	at := time.Unix(300, 0)
	s := Snapshot{
		Senders:   []SenderObservation{{ObserverID: "primary", PID: 10, BackendStart: at, SampledAt: at, SlotName: "slot", SlotType: "logical"}},
		Receivers: []ReceiverObservation{{ObserverID: "standby", PID: 20, SampledAt: at, Status: "starting", SlotName: "slot"}},
	}
	s.DeriveRelationships()
	for _, edge := range s.Relationships {
		if edge.Confidence != Confirmed || edge.State != LinkUnresolved {
			t.Fatalf("non-streaming/logical metadata inferred a physical peer: %+v", edge)
		}
		if edge.Sender != nil && !strings.HasPrefix(edge.ToID, "unknown:") {
			t.Fatalf("logical sender acquired a receiver identity: %+v", edge)
		}
		if edge.Receiver != nil && !strings.HasPrefix(edge.FromID, "unknown:") {
			t.Fatalf("non-streaming receiver acquired a sender identity: %+v", edge)
		}
	}
}

func TestRelationshipIDsRemainStableAcrossSamples(t *testing.T) {
	t0 := time.Unix(1, 0)
	t1 := t0.Add(time.Second)
	sample := func(at time.Time) Snapshot {
		s := Snapshot{Receivers: []ReceiverObservation{{ObserverID: "standby", PID: 42, SampledAt: at, SenderHost: "primary", SenderPort: 5432}}, Subscriptions: []SubscriptionObservation{{ObserverID: "subscriber", Database: "app", Name: "sub", SlotName: "slot", SampledAt: at}}}
		s.DeriveRelationships()
		return s
	}
	a, b := sample(t0), sample(t1)
	if a.Relationships[0].ID != b.Relationships[0].ID || a.Relationships[1].ID != b.Relationships[1].ID {
		t.Fatalf("sample timestamp changed relationship identity: %q/%q %q/%q", a.Relationships[0].ID, b.Relationships[0].ID, a.Relationships[1].ID, b.Relationships[1].ID)
	}
}

func TestLogicalSlotAmbiguityAndDisabledSubscription(t *testing.T) {
	snapshot := Snapshot{
		Senders: []SenderObservation{
			{ObserverID: "publisher-a", PID: 1, SlotName: "shared", SlotType: "logical"},
			{ObserverID: "publisher-b", PID: 2, SlotName: "shared", SlotType: "logical"},
		},
		Subscriptions: []SubscriptionObservation{{ObserverID: "subscriber", SlotName: "shared", Enabled: true}},
	}
	snapshot.DeriveRelationships()
	for _, r := range snapshot.Relationships {
		if r.State == LinkCurrent {
			t.Fatalf("ambiguous publisher inferred: %+v", r)
		}
	}
	snapshot.Senders = snapshot.Senders[:1]
	snapshot.Subscriptions[0].Enabled = false
	snapshot.DeriveRelationships()
	for _, r := range snapshot.Relationships {
		if r.State == LinkCurrent {
			t.Fatalf("disabled subscription inferred: %+v", r)
		}
	}
}
func TestPhysicalSlotCannotInferSelfLink(t *testing.T) {
	s := Snapshot{
		Nodes:     []Node{{ID: "relay", Route: "relay:5432"}},
		Senders:   []SenderObservation{{ObserverID: "relay", SlotName: "shared", SlotType: "physical"}},
		Receivers: []ReceiverObservation{{ObserverID: "relay", SlotName: "shared", Status: "streaming", SenderHost: "relay", SenderPort: 5432}},
	}
	s.DeriveRelationships()
	for _, r := range s.Relationships {
		if r.State == LinkCurrent {
			t.Fatalf("self link inferred: %+v", r)
		}
	}
}
func TestStaleHistoryBoundedUnderSessionChurn(t *testing.T) {
	previous := Snapshot{}
	for i := 0; i < maxStaleRelationships; i++ {
		previous.Relationships = append(previous.Relationships, Relationship{ID: fmt.Sprint(i), State: LinkStale, Confidence: Stale, StaleAt: time.Unix(int64(i+1), 0)})
	}
	for i := maxStaleRelationships; i < maxStaleRelationships+20; i++ {
		current := Snapshot{CompletedAt: time.Unix(int64(i+1), 0), Relationships: []Relationship{{ID: fmt.Sprint(i), State: LinkCurrent}}}
		previous = MarkUnobservedAsStale(previous, current)
	}
	if len(previous.Relationships) != maxStaleRelationships+1 {
		t.Fatalf("history size=%d", len(previous.Relationships))
	}
	if previous.Relationships[0].State != LinkCurrent {
		t.Fatal("current observation lost")
	}
	for _, r := range previous.Relationships[1:] {
		if r.ID == "0" || r.State != LinkStale || r.Confidence != Stale {
			t.Fatalf("unexpected retained history: %+v", r)
		}
	}
}
