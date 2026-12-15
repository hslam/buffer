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
