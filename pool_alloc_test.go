// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

//go:build !race

package buffer

import "testing"

func TestNewBuffersAllocs(t *testing.T) {
	allocs := testing.AllocsPerRun(100, func() {
		buffersSink = NewBuffers(pageSize)
	})
	// One allocation for Buffers and one for all small pools.
	if allocs > 2 {
		t.Fatalf("NewBuffers allocated %v times, want at most 2", allocs)
	}
}

// The race detector makes sync.Pool randomly discard buffers.
func TestPoolReuseAllocs(t *testing.T) {
	p := NewBuffers(pageSize).AssignPool(64 << 10)
	allocs := testing.AllocsPerRun(1000, func() {
		buf := p.GetBuffer(0)
		p.PutBuffer(buf[:0])
	})
	if allocs != 0 {
		t.Fatalf("reusing a buffer allocated %v times per round trip", allocs)
	}
}

func TestBuffersReuseSmallPool(t *testing.T) {
	bs := NewBuffers(2 * threshold)
	allocs := testing.AllocsPerRun(1000, func() {
		buf := bs.GetBuffer(threshold/2 + 1)
		bs.PutBuffer(buf[:0])
	})
	if allocs != 0 {
		t.Fatalf("reusing a 64 KiB buffer allocated %v times per round trip", allocs)
	}
}

func TestBuffersReuseLargePool(t *testing.T) {
	for _, tc := range []struct{ page, size int }{
		{1024, threshold + 1},
		{1500, 100003},
		{2 * threshold, threshold + 1},
		{8, threshold + 8*poolsPerTable},
		{8, threshold + 8*poolsPerTable + 1},
		{8, (4 << 20) + 1}, // fourth table
		{9, (threshold/9+poolsPerTable)*9 + 1},
	} {
		bs := NewBuffers(tc.page)
		allocs := testing.AllocsPerRun(100, func() {
			buf := bs.GetBuffer(tc.size)
			bs.PutBuffer(buf[:0])
		})
		if allocs != 0 {
			t.Errorf("page %d, size %d: got %v allocations per round trip, want 0", tc.page, tc.size, allocs)
		}
	}
}

func TestBuffersRejectUnalignedOverflowAllocs(t *testing.T) {
	for _, page := range []int{8, 9} {
		last := int(newTwoTableBuffers(page).tables[1].limit)
		buf := make([]byte, last+1)
		// Use a fresh instance each time so warm-up cannot hide the first lookup.
		baseline := testing.AllocsPerRun(100, func() {
			buffersSink = newTwoTableBuffers(page)
		})
		got := testing.AllocsPerRun(100, func() {
			buffersSink = newTwoTableBuffers(page)
			buffersSink.PutBuffer(buf[:0])
		})
		if got > baseline {
			t.Errorf("page %d: rejecting an unaligned buffer added %v allocations", page, got-baseline)
		}
	}
}

// Check reuse directly because checkptr instrumentation can add allocations
// to sync.Map lookups even when the buffer itself is reused.
func TestBuffersReuseOverflowPool(t *testing.T) {
	for _, page := range []int{8, 9} {
		bs := newTwoTableBuffers(page)
		size := int(bs.tables[1].limit) + 1
		buf := bs.GetBuffer(size)
		reused := false
		for i := 0; i < 10; i++ {
			first := &buf[0]
			bs.PutBuffer(buf[:0])
			buf = bs.GetBuffer(size)
			if &buf[0] == first {
				reused = true
				break
			}
		}
		if !reused {
			t.Errorf("page %d: no buffer was reused beyond the indexed range", page)
		}
	}
}
