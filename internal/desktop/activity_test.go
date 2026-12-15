package desktop

import "testing"

// State lists the server's activity log, so a publish shows up on this PC.
func TestStateIncludesActivityFromServer(t *testing.T) {
	r := newRig(t)
	r.publishMR("Example Pack", "first", map[string]string{"mods/a.jar": "a"})

	st := r.svc.State(r.ctx)
	if !st.ServerOK {
		t.Fatalf("server not reachable: %q", st.Error)
	}
	var found bool
	for _, a := range st.Activity {
		if a.Kind == "published" && a.Version == 1 && a.Actor == "test" {
			found = true
		}
	}
	if !found {
		t.Errorf("state activity = %+v, want a published v1 entry", st.Activity)
	}
}
