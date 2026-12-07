// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

package buffer

import (
	"sync"
	"testing"
)

func TestAssignPool(t *testing.T) {
	buffers := NewBuffers(0)
	if buffers.pageSize != minPageSize {
		t.Errorf("should be %d, but got %d", minPageSize, buffers.pageSize)
	}
	if buffers.AssignPool(threshold) != buffers.pools[len(buffers.pools)-1] {
		t.Fatalf("expected size %d to use the last small pool", threshold)
	}
	for i := 0; i < 65*1024; i++ {
		size := i
		p := AssignPool(size)
		if p.AlignedSize() < size {
			t.Error(p.size)
		}
		buf := GetBuffer(size)
		if len(buf) < size {
			t.Error(len(buf))
		}
		PutBuffer(buf)
	}
}

func TestBucketInitialization(t *testing.T) {
	bs := NewBuffers(pageSize)
	bs.PutBuffer(bs.GetBuffer(threshold))
	for i := range bs.buckets {
		if defaultBuffers.buckets[i].pools == nil {
			t.Fatalf("default bucket %d has no map", i)
		}
		if bs.buckets[i].pools != nil {
			t.Fatalf("new bucket %d already has a map", i)
		}
	}
}

func TestConcurrentAssignPool(t *testing.T) {
	bs := NewBuffers(pageSize)
	const first = threshold + pageSize
	sizes := [2]int{first, first + numBuckets*pageSize}
	var pools [8]*Pool
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range pools {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			pools[i] = bs.AssignPool(sizes[i%len(sizes)])
		}(i)
	}
	close(start)
	wg.Wait()

	for i, p := range pools {
		size := sizes[i%len(sizes)]
		if p == nil || p.AlignedSize() != size || bs.AssignPool(size) != p {
			t.Fatalf("concurrent requests for size %d did not retain the same pool", size)
		}
	}
	for i := range bs.buckets {
		if i != first/pageSize%numBuckets && bs.buckets[i].pools != nil {
			t.Fatalf("unused bucket %d was initialized", i)
		}
	}
}

func TestAssignPoolAlignmentLimit(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	bs := NewBuffers(1024)
	lastPage := maxInt - maxInt%bs.pageSize
	for _, size := range []int{lastPage - 1, lastPage} {
		if got := bs.AssignPool(size).AlignedSize(); got != lastPage {
			t.Fatalf("AssignPool(%d) aligned to %d, want %d", size, got, lastPage)
		}
	}
	if got := NewBuffers(maxInt).AssignPool(maxInt - 1).AlignedSize(); got != maxInt {
		t.Fatalf("expected alignment to max int, got %d", got)
	}

	defer func() {
		if got := recover(); got != "buffer: aligned size overflows int" {
			t.Errorf("expected alignment overflow panic, got %v", got)
		}
	}()
	bs.AssignPool(lastPage + 1)
}

func TestBuffersRoundTrip(t *testing.T) {
	for _, page := range []int{1024, 2 * threshold} {
		bs := NewBuffers(page)
		for _, size := range []int{threshold/2 + 1, threshold - 1, threshold, threshold + 1} {
			buf := bs.GetBuffer(size)
			if size == threshold && cap(buf) != threshold {
				t.Fatalf("page %d: 64 KiB request returned capacity %d", page, cap(buf))
			}
			if bs.poolForReturn(cap(buf)) != bs.AssignPool(size) {
				t.Fatalf("page %d: buffer with capacity %d should return to the pool for request %d", page, cap(buf), size)
			}
			bs.PutBuffer(buf[:0])
		}
	}
}

func TestPoolPutBufferOversized(t *testing.T) {
	p := NewBuffers(1024).AssignPool(8)
	buf := make([]byte, 8, 16)
	if allocs := testing.AllocsPerRun(100, func() { p.PutBuffer(buf) }); allocs != 0 {
		t.Errorf("discarding an oversized buffer allocated %v times per call", allocs)
	}
	if got := cap(p.GetBuffer(0)); got != p.AlignedSize() {
		t.Errorf("buffer capacity = %d, want %d", got, p.AlignedSize())
	}
}

func TestBuffersPutBufferUnaligned(t *testing.T) {
	bs := NewBuffers(1024)
	bs.PutBuffer(make([]byte, 70000))
	for i := range bs.buckets {
		if len(bs.buckets[i].pools) != 0 {
			t.Fatalf("returning an unaligned buffer created a pool in bucket %d", i)
		}
	}
}

func BenchmarkAssignPool(b *testing.B) {
	bs := NewBuffers(1024)
	for i := 0; i < b.N; i++ {
		size := i % (64 * 1024)
		bs.AssignPool(size)
	}
}

func BenchmarkAssignSizedPool(b *testing.B) {
	bs := NewBuffers(1024)
	size := 65 * 1024
	bs.AssignPool(size)
	for i := 0; i < b.N; i++ {
		bs.AssignPool(size)
	}
}

func BenchmarkBuffers(b *testing.B) {
	bs := NewBuffers(1024)
	for i := 0; i < b.N; i++ {
		size := i % (64 * 1024)
		buf := bs.GetBuffer(size)
		bs.PutBuffer(buf)
	}
}

func BenchmarkSizedBuffer(b *testing.B) {
	bs := NewBuffers(1024)
	size := 64 * 1024
	p := bs.AssignPool(size)
	for i := 0; i < b.N; i++ {
		buf := p.GetBuffer(size)
		p.PutBuffer(buf)
	}
}
