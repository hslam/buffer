// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

package buffer

import (
	"runtime"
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

func TestSmallPoolsIndependent(t *testing.T) {
	first := NewBuffers(pageSize)
	second := NewBuffers(2 * threshold)
	seen := make(map[*sync.Pool]bool)
	for i := range first.pools {
		size := 1 << uint(i+minPoolShift)
		for _, p := range []*Pool{first.pools[i], second.pools[i]} {
			if p == nil || p.pool == nil || seen[p.pool] {
				t.Fatalf("expected a distinct pool for size %d", size)
			}
			seen[p.pool] = true
		}

		a, b := first.GetBuffer(size), second.GetBuffer(size)
		if cap(a) != size || cap(b) != size {
			t.Fatalf("size %d: got capacities %d and %d", size, cap(a), cap(b))
		}
		a[size-1], b[size-1] = 1, 2
		if a[size-1] != 1 || b[size-1] != 2 {
			t.Fatalf("size %d: buffers from different instances share storage", size)
		}
	}
}

func TestChunkInitialization(t *testing.T) {
	bs := NewBuffers(pageSize)
	bs.PutBuffer(bs.GetBuffer(threshold))
	for i := range bs.chunks {
		if defaultBuffers.chunks[i] == nil {
			t.Fatalf("default chunk %d is missing", i)
		}
		if bs.chunks[i] != nil {
			t.Fatalf("new chunk %d already exists", i)
		}
	}
}

func TestConcurrentAssignPool(t *testing.T) {
	bs := NewBuffers(pageSize)
	const first = threshold + pageSize
	sizes := [...]int{
		first,
		first + pageSize,
		first + poolsPerChunk*pageSize,
		first + numChunks*poolsPerChunk*pageSize,
	}
	var pools [4 * len(sizes)]*Pool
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
	for i := range bs.chunks {
		if i > 1 && bs.chunks[i] != nil {
			t.Fatalf("unused chunk %d was initialized", i)
		}
	}
}

func TestAssignPoolPageSizes(t *testing.T) {
	const slots = numChunks * poolsPerChunk
	// A 1500-byte page does not divide the small-pool threshold evenly.
	for _, page := range []int{minPageSize, 512, pageSize - 1, pageSize, pageSize + 1, 1500, 4096, threshold, 2 * threshold} {
		bs := NewBuffers(page)
		firstAlignedSize := (threshold/page + 1) * page

		// Create every pool, including two overflow entries, with an unaligned request.
		pools := make([]*Pool, slots+2)
		for i := range pools {
			alignedSize := firstAlignedSize + i*page
			pools[i] = bs.AssignPool(alignedSize - 1)
		}
		for i, chunk := range bs.chunks {
			if chunk == nil {
				t.Fatalf("page %d: chunk %d was not initialized", page, i)
			}
		}

		firstSize := threshold + 1
		for i, p := range pools {
			alignedSize := firstAlignedSize + i*page
			if got := p.AlignedSize(); got != alignedSize {
				t.Fatalf("page %d, index %d: got capacity %d, want %d", page, i, got, alignedSize)
			}
			for _, size := range []int{firstSize, alignedSize - 1, alignedSize} {
				if bs.AssignPool(size) != p {
					t.Fatalf("page %d: request %d did not reuse the pool for capacity %d", page, size, alignedSize)
				}
			}
			if i < slots {
				chunk := (*poolChunk)(bs.chunks[i/poolsPerChunk])
				if (*Pool)(chunk[i%poolsPerChunk]) != p {
					t.Fatalf("page %d: expected capacity %d at index %d", page, alignedSize, i)
				}
			}
			if got, ok := bs.overflow.Load(alignedSize); ok != (i >= slots) || ok && got != p {
				t.Fatalf("page %d, index %d: unexpected overflow placement for capacity %d", page, i, alignedSize)
			}
			firstSize = alignedSize + 1
		}
	}
}

func TestLargePoolLookup(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	pages := []int{1500, maxInt}
	for page := minPageSize; page > 0; page <<= 1 {
		pages = append(pages, page, page+1)
	}
	for _, page := range pages {
		bs := NewBuffers(page)
		// Walk the pages without multiplying the slot count by a huge page size.
		alignedSize := threshold / page * page
		for i := 0; i < numChunks*poolsPerChunk; i++ {
			if alignedSize > maxInt-page {
				alignedSize = maxInt
				break
			}
			first := alignedSize + 1
			if i == 0 {
				first = threshold + 1
			}
			alignedSize += page
			if uint(alignedSize) > bs.fastLimit {
				t.Fatalf("page %d: capacity %d exceeds fast limit %d", page, alignedSize, bs.fastLimit)
			}
			index := bs.largePoolIndex(first)
			if index != uint(i) || bs.largePoolIndex(alignedSize) != uint(i) {
				t.Fatalf("page %d: requests %d through %d should map to slot %d", page, first, alignedSize, i)
			}
			if bs.lookupLargePool(index) != nil {
				t.Fatalf("page %d: expected an empty slot for %d", page, first)
			}
			p := bs.AssignPool(first)
			if p.size != alignedSize || bs.lookupLargePool(index) != p || bs.AssignPool(alignedSize) != p {
				t.Fatalf("page %d: requests %d through %d should use the same pool", page, first, alignedSize)
			}
		}
		if bs.fastLimit != uint(alignedSize) {
			t.Fatalf("page %d: fast limit %d, want %d", page, bs.fastLimit, alignedSize)
		}
		if alignedSize <= maxInt-page {
			p := bs.AssignPool(alignedSize + 1)
			if got, ok := bs.overflow.Load(alignedSize + page); !ok || got != p {
				t.Fatalf("page %d: request %d should use the overflow map", page, alignedSize+1)
			}
		}
	}
}

func TestAssignPoolAlignmentLimit(t *testing.T) {
	for page := minPageSize; page > 0; page <<= 1 {
		testAssignPoolAlignmentLimit(t, page-1)
		testAssignPoolAlignmentLimit(t, page)
		testAssignPoolAlignmentLimit(t, page+1)
	}
	testAssignPoolAlignmentLimit(t, 1500)
	testAssignPoolAlignmentLimit(t, int(^uint(0)>>1))
}

func testAssignPoolAlignmentLimit(t *testing.T, page int) {
	t.Helper()
	maxInt := int(^uint(0) >> 1)
	bs := NewBuffers(page)
	lastPage := maxInt - maxInt%bs.pageSize
	for _, size := range []int{lastPage - 1, lastPage} {
		if got := bs.AssignPool(size).AlignedSize(); got != lastPage {
			t.Fatalf("page %d: AssignPool(%d) aligned to %d, want %d", page, size, got, lastPage)
		}
	}
	if lastPage == maxInt {
		return
	}
	if bs.largePoolIndex(lastPage+1) == bs.largePoolIndex(lastPage) {
		t.Fatalf("page %d: capacity %d mapped to the last full page", page, lastPage+1)
	}

	checkOverflow := func(name string, call func()) {
		t.Helper()
		defer func() {
			if got := recover(); got != "buffer: aligned size overflows int" {
				t.Errorf("page %d: expected %s to panic on alignment overflow, got %v", page, name, got)
			}
		}()
		call()
	}
	checkOverflow("AssignPool", func() { bs.AssignPool(lastPage + 1) })
	checkOverflow("GetBuffer", func() { bs.GetBuffer(lastPage + 1) })
}

func TestBuffersRoundTrip(t *testing.T) {
	for _, page := range []int{1024, 1500, 2 * threshold} {
		bs := NewBuffers(page)
		for _, size := range []int{threshold/2 + 1, threshold - 1, threshold, threshold + 1} {
			buf := bs.GetBuffer(size)
			if len(buf) != size {
				t.Fatalf("page %d: got length %d, want %d", page, len(buf), size)
			}
			if size == threshold && cap(buf) != threshold {
				t.Fatalf("page %d: 64 KiB request returned capacity %d", page, cap(buf))
			}
			var p *Pool
			if cap(buf) <= threshold {
				p = bs.pools[assignIndex(cap(buf))]
			} else {
				p = bs.lookupLargePool(bs.largePoolIndex(cap(buf)))
			}
			if p != bs.AssignPool(size) {
				t.Fatalf("page %d: buffer with capacity %d should return to the pool for request %d", page, cap(buf), size)
			}
			bs.PutBuffer(buf[:0])
		}
	}
}

func TestPoolPutBufferZeroLength(t *testing.T) {
	p := newPool(8)
	// The buffer starts inside a larger allocation and has a limited capacity.
	raw := make([]byte, 16)
	p.PutBuffer(raw[1:1:9])
	got := p.GetBuffer(0)
	if len(got) != 8 || cap(got) != 8 {
		t.Fatalf("got len %d, cap %d, want both 8", len(got), cap(got))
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
	for i := range bs.chunks {
		if bs.chunks[i] != nil {
			t.Fatalf("returning an unaligned buffer created a pool in chunk %d", i)
		}
	}

	// Even when the rounded-up pool exists, the capacity must match exactly.
	for _, tc := range []struct{ page, capacity int }{
		{1024, 70000},
		{1500, 70000},
		{2 * threshold, 70000},
		{8, threshold + 8*numChunks*poolsPerChunk + 1},
	} {
		bs := NewBuffers(tc.page)
		p := bs.AssignPool(tc.capacity)
		buf := make([]byte, p.size)
		bs.PutBuffer(buf[:0:tc.capacity])
		if got := p.GetBuffer(0); &got[0] == &buf[0] {
			t.Fatalf("page %d: accepted unaligned capacity %d", tc.page, tc.capacity)
		}
	}
}

func TestBuffersPutBufferDoesNotCreatePool(t *testing.T) {
	var empty Buffers
	empty.PutBuffer(nil)
	empty.PutBuffer(make([]byte, 8))
	empty.PutBuffer(make([]byte, threshold+1))

	const page = 8
	const first = threshold + page
	bs := NewBuffers(page)

	bs.PutBuffer(make([]byte, first))
	if bs.chunks[0] != nil {
		t.Error("returning an unknown capacity created a chunk")
	}

	bs.AssignPool(first)
	bs.PutBuffer(make([]byte, first+page))
	if bs.lookupLargePool(bs.largePoolIndex(first+page)) != nil {
		t.Error("returning an unknown capacity created a pool in an existing chunk")
	}

	const overflow = first + numChunks*poolsPerChunk*page
	bs.PutBuffer(make([]byte, overflow))
	if _, ok := bs.overflow.Load(overflow); ok {
		t.Error("returning an unknown capacity created an overflow pool")
	}
}

var buffersSink *Buffers

func BenchmarkNewBuffers(b *testing.B) {
	b.Run("Local", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			runtime.KeepAlive(NewBuffers(pageSize))
		}
	})
	b.Run("Retained", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			buffersSink = NewBuffers(pageSize)
		}
	})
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

func BenchmarkBuffersParallel(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"4KiB", 4 << 10},
		{"64KiB", 64 << 10},
		{"128KiB", 128 << 10},
	} {
		b.Run(tc.name, func(b *testing.B) {
			bs := NewBuffers(pageSize)
			bs.PutBuffer(bs.GetBuffer(tc.size))
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					buf := bs.GetBuffer(tc.size)
					bs.PutBuffer(buf)
				}
			})
		})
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
