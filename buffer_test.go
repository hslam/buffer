// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

package buffer

import (
	"math/bits"
	"math/rand"
	"runtime"
	"sync"
	"testing"
)

func TestAssignPool(t *testing.T) {
	buffers := NewBuffers(0)
	if buffers.tables[0].pageSize != minPageSize {
		t.Errorf("should be %d, but got %d", minPageSize, buffers.tables[0].pageSize)
	}
	for _, size := range []int{-int(^uint(0)>>1) - 1, -1, 0, 1, 1 << minPoolShift} {
		if buffers.AssignPool(size) != buffers.pools[0] {
			t.Fatalf("expected size %d to use the first small pool", size)
		}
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
	for i := range bs.tables {
		for j, chunk := range bs.tables[i].chunks {
			if i == 0 && defaultBuffers.tables[i].chunks[j] == nil {
				t.Fatalf("default chunk %d is missing", j)
			}
			if chunk != nil {
				t.Fatalf("new table %d chunk %d already exists", i, j)
			}
		}
	}
}

// Keep overflow buffers small enough to allocate in tests.
func newTwoTableBuffers(page int) *Buffers {
	bs := NewBuffers(page)
	for i := 2; i < len(bs.tables); i++ {
		bs.tables[i] = poolTable{}
	}
	return bs
}

func TestConcurrentAssignPool(t *testing.T) {
	// With 8-byte pages all eight tables fit even on 32-bit systems.
	const page = 8
	bs := NewBuffers(page)
	const first = threshold + page
	const second = threshold + poolsPerTable*page + 4*page
	sizes := [...]int{
		first,
		first + page,
		first + poolsPerChunk*page,
		second,
		second + poolsPerChunk*4*page,
		int(bs.tables[numTables-1].limit),
		int(bs.tables[numTables-1].limit) + page,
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
	for i := range bs.tables[0].chunks {
		if i > 1 && bs.tables[0].chunks[i] != nil {
			t.Fatalf("unused chunk %d was initialized", i)
		}
	}
}

func TestAssignPoolPageSizes(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	// 1500 doesn't divide the threshold evenly. With 1600-byte pages,
	// the third table needs a larger tableBias than the first two.
	for _, initial := range []int{minPageSize, 512, pageSize - 1, pageSize, pageSize + 1, 1500, 1600, 4096, threshold, 2 * threshold} {
		bs := NewBuffers(initial)
		page, last := initial, threshold
		for i := range bs.tables {
			table := &bs.tables[i]
			if table.pageSize != page {
				t.Fatalf("initial page %d, table %d: got page %d, want %d", initial, i, table.pageSize, page)
			}
			// The next page may start before the preceding table ends.
			alignedSize := last / page * page
			for slot := 0; slot < poolsPerTable && alignedSize <= maxInt-page; slot++ {
				first := last + 1
				alignedSize += page
				p := bs.AssignPool(first)
				if p.AlignedSize() != alignedSize || bs.AssignPool(alignedSize) != p {
					t.Fatalf("page %d: requests %d through %d should use the same pool", page, first, alignedSize)
				}
				chunk := (*poolChunk)(table.chunks[slot/poolsPerChunk])
				if chunk == nil || (*Pool)(chunk[slot%poolsPerChunk]) != p {
					t.Fatalf("page %d: expected capacity %d at table %d slot %d", page, alignedSize, i, slot)
				}
				if _, ok := bs.overflow.Load(alignedSize); ok {
					t.Fatalf("page %d: unexpected overflow placement for capacity %d", page, alignedSize)
				}
				last = alignedSize
			}
			if table.limit != uint(last) {
				t.Fatalf("page %d: table %d limit %d, want %d", page, i, table.limit, last)
			}
			if last > maxInt-page {
				break
			}
			page *= 4
		}
		if last <= maxInt-initial {
			p := bs.AssignPool(last + 1)
			if got, ok := bs.overflow.Load(last + initial); !ok || got != p || bs.AssignPool(last+initial) != p {
				t.Fatalf("page %d: request %d should use the overflow map", initial, last+1)
			}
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
		table := &bs.tables[0]
		// Walk the pages without multiplying the slot count by a huge page size.
		alignedSize := threshold / page * page
		for i := 0; i < poolsPerTable; i++ {
			if alignedSize > maxInt-page {
				break
			}
			first := alignedSize + 1
			if i == 0 {
				first = threshold + 1
			}
			alignedSize += page
			if uint(alignedSize) > table.limit {
				t.Fatalf("page %d: capacity %d exceeds table limit %d", page, alignedSize, table.limit)
			}
			index := table.largePoolIndex(first)
			if index != uint(i) || table.largePoolIndex(alignedSize) != uint(i) {
				t.Fatalf("page %d: requests %d through %d should map to slot %d", page, first, alignedSize, i)
			}
			if table.lookupLargePool(index) != nil {
				t.Fatalf("page %d: expected an empty slot for %d", page, first)
			}
			p := bs.AssignPool(first)
			if p.size != alignedSize || table.lookupLargePool(index) != p || bs.AssignPool(alignedSize) != p {
				t.Fatalf("page %d: requests %d through %d should use the same pool", page, first, alignedSize)
			}
		}
		if table.limit != uint(alignedSize) {
			t.Fatalf("page %d: table limit %d, want %d", page, table.limit, alignedSize)
		}
	}
}

func TestDefaultTableLimits(t *testing.T) {
	const MiB = 1 << 20
	limits := []int64{
		8*MiB + threshold, 40*MiB + threshold, 168*MiB + threshold, 680*MiB + threshold,
		2728 * MiB, 10920 * MiB, 43688 * MiB, 174752 * MiB,
	}
	if bits.UintSize == 32 {
		limits = limits[:5]
		limits[4] = 2048*MiB - 256*1024
	}
	bs := NewBuffers(pageSize)
	for i, limit := range limits {
		if got := int64(bs.tables[i].limit); got != limit {
			t.Fatalf("table %d: limit %d, want %d", i, got, limit)
		}
	}
	last := int(limits[len(limits)-1])
	if bs.nextTable(last+1) != nil {
		t.Fatalf("request %d should use the overflow map", last+1)
	}
}

func TestTableMatchesLinearScan(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	rng := rand.New(rand.NewSource(1))
	for _, page := range []int{minPageSize, 9, pageSize, 1500, 1600, 1 << 30, maxInt} {
		bs := NewBuffers(page)
		check := func(size int) {
			for i := range bs.tables {
				table := &bs.tables[i]
				if uint(size) <= table.limit {
					p := bs.AssignPool(size)
					if table.lookupLargePool(table.largePoolIndex(size)) != p {
						t.Fatalf("page %d: request %d should use table %d", page, size, i)
					}
					return
				}
			}
			if bs.nextTable(size) != nil {
				t.Fatalf("page %d: request %d should use the overflow map", page, size)
			}
		}

		// bits.Len changes at powers of two.
		for size := 2 * threshold; size > 0; size <<= 1 {
			check(size - 1)
			check(size)
			check(size + 1)
		}
		// Sample each table separately so even small ranges are covered.
		start := threshold
		for i := range bs.tables {
			limit := int(bs.tables[i].limit)
			if limit == 0 {
				break
			}
			check(start + 1)
			check(limit)
			for j := 0; j < 100; j++ {
				check(start + 1 + rng.Intn(limit-start))
			}
			start = limit
		}
		if start < maxInt {
			check(start + 1)
			check(maxInt)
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
	table := &bs.tables[0]
	lastPage := maxInt - maxInt%table.pageSize
	for _, size := range []int{lastPage - 1, lastPage} {
		if got := bs.AssignPool(size).AlignedSize(); got != lastPage {
			t.Fatalf("page %d: AssignPool(%d) aligned to %d, want %d", page, size, got, lastPage)
		}
	}
	if lastPage == maxInt {
		return
	}
	if table.largePoolIndex(lastPage+1) == table.largePoolIndex(lastPage) {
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
				// The only large request here, threshold+1 bytes, maps to slot 0 of table 0.
				table := &bs.tables[0]
				p = table.lookupLargePool(table.largePoolIndex(cap(buf)))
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
	for i := range bs.tables[0].chunks {
		if bs.tables[0].chunks[i] != nil {
			t.Fatalf("returning an unaligned buffer created a pool in chunk %d", i)
		}
	}

	// Even when the rounded-up pool exists, the capacity must match exactly.
	for _, tc := range []struct{ page, capacity int }{
		{1024, 70000},
		{1500, 70000},
		{2 * threshold, 70000},
		{8, threshold + 8*poolsPerTable + 1},
		{8, threshold + (8+32)*poolsPerTable + 1},
	} {
		bs := newTwoTableBuffers(tc.page)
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
	bs := newTwoTableBuffers(page)
	table := &bs.tables[0]

	bs.PutBuffer(make([]byte, first))
	if table.chunks[0] != nil {
		t.Error("returning an unknown capacity created a chunk")
	}

	bs.AssignPool(first)
	bs.PutBuffer(make([]byte, first+page))
	if table.lookupLargePool(table.largePoolIndex(first+page)) != nil {
		t.Error("returning an unknown capacity created a pool in an existing chunk")
	}

	table = &bs.tables[1]
	second := int(bs.tables[0].limit) + table.pageSize
	bs.PutBuffer(make([]byte, second))
	if table.chunks[0] != nil {
		t.Error("returning an unknown capacity created a chunk in the second table")
	}
	bs.AssignPool(second)
	bs.PutBuffer(make([]byte, second+table.pageSize))
	if table.lookupLargePool(1) != nil {
		t.Error("returning an unknown capacity created a pool in the second table")
	}

	overflow := int(table.limit) + page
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
