// Package ledger keeps a running balance of signed entries.
package ledger

// Ledger holds entries in the order they were added.
type Ledger struct {
	entries []int64
}

// Add records one entry, in cents.
func (l *Ledger) Add(cents int64) {
	l.entries = append(l.entries, cents)
}

// Balance returns the sum of every entry, in cents.
func (l *Ledger) Balance() int64 {
	var total int64
	for _, e := range l.entries {
		total += e
	}
	return total
}
