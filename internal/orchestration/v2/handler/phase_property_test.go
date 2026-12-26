package handler

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// TestSetPhase_Property drives one process through random sequences of setPhase and
// forceIdle calls, starting from a nil phase (a newly spawned worker), and checks the
// invariants the central writers promise.
func TestSetPhase_Property(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		proc := &repository.Process{ID: "worker-1"}
		steps := rapid.IntRange(1, 50).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			// A handler sets TaskID alongside a non-Idle phase; model that so clearing is observable.
			if rapid.Bool().Draw(t, "assignTask") && proc.Phase != nil && *proc.Phase != events.ProcessPhaseIdle {
				proc.TaskID = "perles-abc1.2"
			}

			beforePhase := proc.Phase
			beforeTaskID := proc.TaskID
			from := currentPhase(proc)

			if rapid.IntRange(0, 9).Draw(t, "op") == 0 {
				forceIdle(proc)
				if beforePhase == nil && proc.Phase != nil {
					t.Fatalf("forceIdle gave a nil-phase process a phase")
				}
				if proc.TaskID != "" {
					t.Fatalf("forceIdle left TaskID %q", proc.TaskID)
				}
			} else {
				to := rapid.SampledFrom(allPhases).Draw(t, "to")
				err := setPhase(proc, to)
				if err == nil {
					if !IsValidTransition(from, to) {
						t.Fatalf("setPhase accepted %s -> %s, which is not a ValidTransitions edge", from, to)
					}
					if proc.Phase == nil || *proc.Phase != to {
						t.Fatalf("setPhase accepted %s -> %s but Phase is %v", from, to, proc.Phase)
					}
				} else {
					if IsValidTransition(from, to) {
						t.Fatalf("setPhase rejected valid edge %s -> %s: %v", from, to, err)
					}
					if proc.Phase != beforePhase || proc.TaskID != beforeTaskID {
						t.Fatalf("rejected %s -> %s changed Phase or TaskID", from, to)
					}
				}
			}

			if proc.Phase != nil && *proc.Phase == events.ProcessPhaseIdle && proc.TaskID != "" {
				t.Fatalf("Phase is Idle but TaskID is %q", proc.TaskID)
			}
		}
	})
}
