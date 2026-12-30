//go:build localperf

package app

import (
	"context"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/provider"
)

func TestAllocationIdleQuota(t *testing.T) {
	q := newQuotaOwner(func(context.Context, string, time.Time) provider.QuotaUsageResult {
		return provider.QuotaUsageResult{}
	})
	r := &runtime{}
	r.ov.Provider = "anthropic"
	allocs := testing.AllocsPerRun(100, func() {
		q.pump(r)
	})
	if allocs != 0 {
		t.Fatalf("idle quota pump allocations = %v, want 0", allocs)
	}
}
