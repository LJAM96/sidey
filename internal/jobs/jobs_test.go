package jobs

import "testing"

// TestValidTransition covers the job lifecycle guard used by Update:
// only claimed/in-progress jobs may progress or terminate, and
// re-entering in_progress (heartbeat) from in_progress is allowed.
func TestValidTransition(t *testing.T) {
	cases := []struct {
		from, to string
		want     bool
	}{
		{StateClaimed, StateInProgress, true},
		{StateInProgress, StateInProgress, true},
		{StateClaimed, StateCompleted, true},
		{StateInProgress, StateCompleted, true},
		{StateInProgress, StateFailed, true},
		{StateClaimed, StateFailed, true},
		{StatePending, StateInProgress, false},
		{StatePending, StateCompleted, false},
		{StateCompleted, StateInProgress, false},
		{StateCompleted, StateFailed, false},
		{StateFailed, StateCompleted, false},
		{StateDead, StateInProgress, false},
		{StateClaimed, StateClaimed, false},
		{StateClaimed, StatePending, false},
		{StateClaimed, StateDead, false},
	}
	for _, c := range cases {
		if got := validTransition(c.from, c.to); got != c.want {
			t.Errorf("validTransition(%q, %q) = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestTerminalErrorCategories(t *testing.T) {
	// Failures retrying cannot fix must stay terminal so the reaper
	// retires them to dead instead of hammering Apple/the device.
	for _, cat := range []string{"auth", "certificate", "provisioning", "entitlement", "unsupported_job_type"} {
		if !terminalErrorCategories[cat] {
			t.Errorf("category %q should be terminal", cat)
		}
	}
	for _, cat := range []string{"install_failed", "install_timeout", "verification_failed", "rsd_unavailable", "refresh_failed"} {
		if terminalErrorCategories[cat] {
			t.Errorf("category %q is transient and must stay retryable", cat)
		}
	}
}
