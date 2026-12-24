package index

import (
	"path/filepath"
	"sync"
)

// CheckoutIndex returns the symbol index of a checkout that has no .rts/ of
// its own — a linked worktree on its own branch, usually — built in memory
// and never written, so no .rts directory ever appears in it.
//
// It is what record_feature resolves branch-only names against, and what
// find_symbol falls back to when the main index misses. Both used to need
// it only once per call; find_symbol is called over and over in a session,
// and rebuilding a worktree's index on every miss would cost about a second
// each time on steroidd, against 80 ms to confirm a kept one is current. So
// the index is kept for the life of the process, with the content
// fingerprints taken when it was built, and is rebuilt only when those show
// the checkout's code has moved (DriftSince, the same check that decides
// when the main index is stale).
//
// At most maxCheckoutIndexes are kept, the most recently used: a session in a
// worktree needs only its own, and a dispatcher resolving names across many
// workers' worktrees must not hold an index of every one of them.
func CheckoutIndex(dir string) (*IndexFile, error) {
	dir = filepath.Clean(dir)

	checkoutIndexes.mu.Lock()
	defer checkoutIndexes.mu.Unlock()

	for i, e := range checkoutIndexes.entries {
		if e.dir != dir {
			continue
		}
		if drift, err := DriftSince(dir, e.fp); err == nil && !drift.Stale() {
			checkoutIndexes.entries = append(append([]*checkoutEntry{e}, checkoutIndexes.entries[:i]...), checkoutIndexes.entries[i+1:]...)
			return e.idx, nil
		}
		checkoutIndexes.entries = append(checkoutIndexes.entries[:i], checkoutIndexes.entries[i+1:]...)
		break
	}

	// Fingerprints first, then symbols: a file edited between the two reads
	// has a newer mtime than the fingerprints and a different hash, so the
	// next call sees drift and rebuilds rather than trusting a stale index.
	fp, err := BuildFingerprints(dir)
	if err != nil {
		return nil, err
	}
	symbols, err := BuildIndex(dir)
	if err != nil {
		return nil, err
	}
	e := &checkoutEntry{dir: dir, idx: &IndexFile{Version: IndexVersion, GeneratedAt: fp.GeneratedAt, Symbols: symbols}, fp: fp}

	checkoutIndexes.entries = append([]*checkoutEntry{e}, checkoutIndexes.entries...)
	if len(checkoutIndexes.entries) > maxCheckoutIndexes {
		checkoutIndexes.entries = checkoutIndexes.entries[:maxCheckoutIndexes]
	}
	return e.idx, nil
}

// maxCheckoutIndexes bounds the checkout indexes kept in memory. A steroidd
// worktree's index is about 90,000 symbols, some 13 MB in memory.
const maxCheckoutIndexes = 3

type checkoutEntry struct {
	dir string
	idx *IndexFile
	fp  *Fingerprints
}

var checkoutIndexes struct {
	mu      sync.Mutex
	entries []*checkoutEntry // most recently used first
}
