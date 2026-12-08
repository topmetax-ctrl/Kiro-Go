package apikey

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// HistoryError reports a settlement whose usage ledger (usage counters, quota
// reservation, last-used time) was committed while its history rows (request
// event, hourly bucket) were not. Quota accounting is intact; only the request
// log and the charts miss this request.
type HistoryError struct {
	Err error
}

func (e *HistoryError) Error() string {
	return "usage recorded, request history not saved: " + e.Err.Error()
}

func (e *HistoryError) Unwrap() error { return e.Err }

// Impact classes of key-store write failures.
const (
	storeOpUsage   = "usage"   // settlement or reservation failed: usage not recorded
	storeOpHistory = "history" // usage recorded; request event or hourly bucket lost
	storeOpCleanup = "cleanup" // retention cleanup failed
)

// Store health status values.
const (
	StoreStatusOK       = "ok"
	StoreStatusDegraded = "degraded"
	StoreStatusCorrupt  = "corrupt"
)

// storeDegradedWindow is how long a non-corruption write error keeps the
// status at degraded. Corruption does not heal by itself, so it stays reported
// until the process restarts on a repaired file.
const storeDegradedWindow = time.Hour

// StoreHealth summarizes key-store write failures since process start, so a
// broken database is visible in the admin UI instead of only in the logs.
type StoreHealth struct {
	Status        string `json:"status"`
	UsageErrors   int64  `json:"usageErrors"`
	HistoryErrors int64  `json:"historyErrors"`
	CleanupErrors int64  `json:"cleanupErrors"`
	CorruptErrors int64  `json:"corruptErrors"`
	LastErrorAt   int64  `json:"lastErrorAt,omitempty"`
	LastErrorOp   string `json:"lastErrorOp,omitempty"`
	LastError     string `json:"lastError,omitempty"`
}

var storeHealth struct {
	mu sync.Mutex
	h  StoreHealth
}

func noteStoreError(op string, err error) {
	if err == nil {
		return
	}
	storeHealth.mu.Lock()
	defer storeHealth.mu.Unlock()
	h := &storeHealth.h
	switch op {
	case storeOpUsage:
		h.UsageErrors++
	case storeOpHistory:
		h.HistoryErrors++
	case storeOpCleanup:
		h.CleanupErrors++
	}
	if IsCorrupt(err) {
		h.CorruptErrors++
	}
	h.LastErrorAt = time.Now().Unix()
	h.LastErrorOp = op
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	h.LastError = msg
}

// StoreHealthSnapshot returns the current key-store health.
func StoreHealthSnapshot() StoreHealth {
	storeHealth.mu.Lock()
	h := storeHealth.h
	storeHealth.mu.Unlock()
	switch {
	case h.CorruptErrors > 0:
		h.Status = StoreStatusCorrupt
	case h.LastErrorAt > 0 && time.Since(time.Unix(h.LastErrorAt, 0)) < storeDegradedWindow:
		h.Status = StoreStatusDegraded
	default:
		h.Status = StoreStatusOK
	}
	return h
}

func resetStoreHealth() {
	storeHealth.mu.Lock()
	storeHealth.h = StoreHealth{}
	storeHealth.mu.Unlock()
}

// IsCorrupt reports whether err is SQLite corruption (SQLITE_CORRUPT or
// SQLITE_NOTADB, including extended codes such as SQLITE_CORRUPT_INDEX).
func IsCorrupt(err error) bool {
	if err == nil {
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 0xff {
		case 11, 26:
			return true
		}
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "malformed")
}
