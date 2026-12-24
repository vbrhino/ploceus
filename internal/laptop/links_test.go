package laptop

import "testing"

// Catches: a disconnect that leaves the connection open, or a second connect that opens another one.
func TestDisconnectEndsWhatConnectKeeps(t *testing.T) {
	l := NewLinks(t.Context())
	ended := 0
	l.ends["alpha"] = func() { ended++ }
	if err := l.Connect("alpha", true); err != nil || ended != 0 {
		t.Error(err, ended)
	}
	if err := l.Connect("alpha", false); err != nil || ended != 1 {
		t.Error(err, ended)
	}
	if err := l.Connect("alpha", false); err == nil || ended != 1 {
		t.Error(err, ended)
	}
}
