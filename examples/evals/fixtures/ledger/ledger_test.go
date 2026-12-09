package ledger

import "testing"

func TestBalanceSumsEveryEntry(t *testing.T) {
	var l Ledger
	l.Add(250)
	l.Add(-100)
	if got := l.Balance(); got != 150 {
		t.Fatalf("Balance() = %d, want 150", got)
	}
}
