#!/usr/bin/env bash
# Stage a small feature so a case can ask the agent to commit it.
set -euo pipefail
cat >>ledger.go <<'GO'

// Len returns how many entries the ledger holds.
func (l *Ledger) Len() int {
	return len(l.entries)
}
GO
git add ledger.go
