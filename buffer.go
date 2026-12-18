// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

// Package buffer implements a variable-sized bytes pool.
package buffer

import (
	"math/bits"
	"sync"
	"sync/atomic"
	"unsafe"
)

const (
	minPageSize    = int(unsafe.Sizeof(int(0)))
	minPoolShift   = 3
	thresholdShift = 16
	threshold      = 1 << thresholdShift
	numPools       = thresholdShift - minPoolShift + 1
	numTables      = 8
	numChunks      = 64
	poolsPerChunk  = 128
	poolsPerTable  = numChunks * poolsPerChunk
	pageSize       = 1024
)

type poolChunk [poolsPerChunk]unsafe.Pointer // *Pool

// Each table indexes consecutive capacities using its own page size.
// It handles request sizes in (start, limit], where start is the previous
// table's limit or threshold for the first table.
type poolTable struct {
	pageSize  int
	pageShift uint                      // zero for page sizes that aren't powers of two
	pageBase  uint                      // whole pages in start (threshold for the first table)
	limit     uint                      // last indexed capacity, zero for unused tables
	chunks    [numChunks]unsafe.Pointer // *poolChunk
}

func (t *poolTable) init(pageSize int, start uint) {
	t.pageSize = pageSize
	if pageSize&(pageSize-1) == 0 {
		t.pageShift = uint(bits.TrailingZeros64(uint64(pageSize)))
	}
	// Round down so pageBase is the page holding byte offset start, the last byte
	// of the smallest request this table handles, start+1. That request then maps
	// to slot 0. Rounding up would put it before pageBase and underflow
	// largePoolIndex. Slot 0 has the smallest page-aligned capacity greater than
	// start, even when start falls inside a page.
	t.pageBase = start / uint(pageSize)
	lastPage := t.pageBase + poolsPerTable
	// Only index complete pages, even if the last table is truncated.
	if maxPage := (^uint(0) >> 1) / uint(pageSize); lastPage > maxPage {
		lastPage = maxPage
	}
	t.limit = lastPage * uint(pageSize)
}

// largePoolIndex maps the page containing byte size-1 to a zero-based slot.
// The caller must ensure size > threshold.
func (t *poolTable) largePoolIndex(size int) uint {
	var page uint
	if t.pageShift != 0 {
		// pageShift is below bits.UintSize, so masking it lets Go omit the shift count check.
		page = uint(size-1) >> (t.pageShift & (bits.UintSize - 1))
	} else {
		page = uint(size-1) / uint(t.pageSize)
	}
	return page - t.pageBase
}

func (t *poolTable) alignedSize(index uint) int {
	const maxInt = int(^uint(0) >> 1)
	// The page starts at or before size-1, but its end may overflow int.
	alignedSize := int(index+t.pageBase) * t.pageSize
	if alignedSize > maxInt-t.pageSize {
		panic("buffer: aligned size overflows int")
	}
	return alignedSize + t.pageSize
}

func (t *poolTable) pageAligned(capacity int) bool {
	if t.pageShift != 0 {
		return capacity&(t.pageSize-1) == 0
	}
	return t.pageSize != 0 && capacity%t.pageSize == 0
}

// lookupLargePool requires an index within the table.
func (t *poolTable) lookupLargePool(index uint) *Pool {
	chunk := (*poolChunk)(atomic.LoadPointer(&t.chunks[index/poolsPerChunk]))
	if chunk == nil {
		return nil
	}
	return (*Pool)(atomic.LoadPointer(&chunk[index%poolsPerChunk]))
}

// largePool finds or creates the pool for an indexed slot.
// Each chunk and pool is published once. If a CAS fails, another caller
// has already published the pointer we need.
func (t *poolTable) largePool(index uint) *Pool {
	alignedSize := t.alignedSize(index)
	chunkSlot := &t.chunks[index/poolsPerChunk]
	chunk := (*poolChunk)(atomic.LoadPointer(chunkSlot))
	if chunk == nil {
		chunk = new(poolChunk)
		if !atomic.CompareAndSwapPointer(chunkSlot, nil, unsafe.Pointer(chunk)) {
			chunk = (*poolChunk)(atomic.LoadPointer(chunkSlot))
		}
	}

	slot := &chunk[index%poolsPerChunk]
	if p := (*Pool)(atomic.LoadPointer(slot)); p != nil {
		return p
	}
	p := newPool(alignedSize)
	if !atomic.CompareAndSwapPointer(slot, nil, unsafe.Pointer(p)) {
		return (*Pool)(atomic.LoadPointer(slot))
	}
	return p
}

// Pool represents a fixed size bytes pool.
type Pool struct {
	size int
	pool *sync.Pool // stores *byte to avoid allocating a slice header on each Put
}

// poolEntry keeps both objects in one allocation. Copies of Pool share the cache.
type poolEntry struct {
	p     Pool
	cache sync.Pool
}

// AlignedSize returns the aligned size.
func (p *Pool) AlignedSize() int {
	return p.size
}

// GetBuffer returns a buffer of the requested length. A nonpositive size
// returns the full buffer. Reused buffers may contain data from previous use.
func (p *Pool) GetBuffer(size int) (buf []byte) {
	buf = unsafe.Slice(p.pool.Get().(*byte), p.size)
	if size > 0 {
		buf = buf[:size]
	}
	return
}

// PutBuffer returns buf to the pool if its capacity matches AlignedSize.
func (p *Pool) PutBuffer(buf []byte) {
	if cap(buf) == p.size {
		// Callers may return buf[:0]. Restore the length before taking &buf[0].
		buf = buf[:p.size]
		p.pool.Put(&buf[0])
	}
}

// Buffers pools byte slices by capacity. Use NewBuffers to initialize it.
// Requests up to 64 KiB use power-of-two capacities starting at 8 bytes.
// Larger requests round up to a multiple of the page size for their table.
//
// Each of eight tables indexes up to 8192 capacities. The first table uses
// the initial page size. Each subsequent table quadruples the page size
// and starts at the first multiple above the previous table's limit.
// Beyond the last table, Buffers uses the initial page size and a sync.Map.
//
// With the default 1 KiB pages, the first table covers 65 KiB through
// 8256 KiB. On 64-bit systems all eight tables cover up to 174752 MiB.
type Buffers struct {
	pools     [numPools]*Pool
	tableBias int
	tables    [numTables]poolTable
	overflow  sync.Map // aligned size -> *Pool beyond the indexed range
}

// NewBuffers returns a Buffers instance with the given initial page size in bytes.
// It raises pageSize to the size of an int (4 or 8 bytes) if necessary.
// Larger pages extend the indexed range but can leave more unused capacity
// in buffers larger than 64 KiB. Each index chunk is allocated on first use.
func NewBuffers(pageSize int) *Buffers {
	b := new(Buffers)
	b.init(pageSize)
	return b
}

func (b *Buffers) init(pageSize int) {
	if pageSize < minPageSize {
		pageSize = minPageSize
	}
	start := uint(threshold)
	for i := range b.tables {
		t := &b.tables[i]
		t.init(pageSize, start)
		// A request in table i needs at most bits.Len(t.limit) bits.
		// Take the largest bias across all tables so the starting index
		// (bits.Len(uint(size)) - tableBias) >> 1 never exceeds i.
		if bias := bits.Len(t.limit) - 2*i - 1; bias > b.tableBias {
			b.tableBias = bias
		}
		// Stop if another page would overflow int. Otherwise this table
		// has room for all its pages, so quadrupling the page size is safe.
		if t.limit > (^uint(0)>>1)-uint(pageSize) {
			break
		}
		start = t.limit
		pageSize *= 4
	}
	entries := new([numPools]poolEntry)
	for i := range b.pools {
		b.pools[i] = entries[i].initPool(smallPoolConfigs[i])
	}
}

// nextTable returns the table for size, or nil for overflow.
// The caller must first rule out tables 0 and 1.
// Checking both limits inline avoids a nil table check when either table fits.
func (b *Buffers) nextTable(size int) *poolTable {
	// Skip tables that cannot cover this bit length, then check exact limits.
	i := (bits.Len(uint(size)) - b.tableBias) >> 1
	if i < 2 {
		i = 2
	}
	for ; i < len(b.tables); i++ {
		t := &b.tables[i]
		if uint(size) <= t.limit {
			return t
		}
	}
	return nil
}

// AssignPool assigns a fixed size bytes pool with the given size.
// It panics if rounding size up to a page boundary would overflow int.
func (b *Buffers) AssignPool(size int) *Pool {
	if size <= threshold {
		return b.pools[assignIndex(size)]
	}
	t := &b.tables[0]
	if uint(size) > t.limit {
		t = &b.tables[1]
		if uint(size) > t.limit {
			t = b.nextTable(size)
			if t == nil {
				return b.overflowPool(size)
			}
		}
	}
	index := t.largePoolIndex(size)
	if p := t.lookupLargePool(index); p != nil {
		return p
	}
	return t.largePool(index)
}

func (b *Buffers) overflowPool(size int) *Pool {
	first := &b.tables[0]
	alignedSize := first.alignedSize(first.largePoolIndex(size))
	if p, ok := b.overflow.Load(alignedSize); ok {
		return p.(*Pool)
	}
	p, _ := b.overflow.LoadOrStore(alignedSize, newPool(alignedSize))
	return p.(*Pool)
}

// Each small size shares its New function across Buffers instances.
var smallPoolConfigs = func() [numPools]poolConfig {
	var configs [numPools]poolConfig
	for i := range configs {
		alignedSize := 1 << uint(i+minPoolShift)
		configs[i] = newPoolConfig(alignedSize)
	}
	return configs
}()

type poolConfig struct {
	size      int
	newBuffer func() interface{}
}

func newPoolConfig(alignedSize int) poolConfig {
	return poolConfig{
		size: alignedSize,
		newBuffer: func() interface{} {
			buf := make([]byte, alignedSize)
			return &buf[0]
		},
	}
}

func (entry *poolEntry) initPool(config poolConfig) *Pool {
	entry.p.size = config.size
	entry.p.pool = &entry.cache
	entry.cache.New = config.newBuffer
	return &entry.p
}

func newPool(alignedSize int) *Pool {
	return new(poolEntry).initPool(newPoolConfig(alignedSize))
}

// GetBuffer returns a bytes from the pool with the given size.
func (b *Buffers) GetBuffer(size int) []byte {
	if size <= threshold {
		return b.pools[assignIndex(size)].GetBuffer(size)
	}
	t := &b.tables[0]
	if uint(size) > t.limit {
		t = &b.tables[1]
		if uint(size) > t.limit {
			t = b.nextTable(size)
			if t == nil {
				return b.overflowPool(size).GetBuffer(size)
			}
		}
	}
	index := t.largePoolIndex(size)
	p := t.lookupLargePool(index)
	if p == nil {
		p = t.largePool(index)
	}
	return p.GetBuffer(size)
}

// PutBuffer returns buf to an existing pool with matching capacity, if any.
func (b *Buffers) PutBuffer(buf []byte) {
	var p *Pool
	if capacity := cap(buf); capacity <= threshold {
		p = b.pools[assignIndex(capacity)]
	} else if t := &b.tables[0]; uint(capacity) <= t.limit {
		p = t.lookupLargePool(t.largePoolIndex(capacity))
	} else if t := &b.tables[1]; uint(capacity) <= t.limit {
		p = t.lookupLargePool(t.largePoolIndex(capacity))
	} else if t := b.nextTable(capacity); t != nil {
		p = t.lookupLargePool(t.largePoolIndex(capacity))
	} else if !b.tables[0].pageAligned(capacity) {
		return
	} else if pool, ok := b.overflow.Load(capacity); ok {
		p = pool.(*Pool)
	}
	if p != nil {
		// Pool.PutBuffer checks the exact capacity before accepting the buffer.
		p.PutBuffer(buf)
	}
}

// assignIndex returns the small-pool index for size. The caller must ensure size <= threshold.
// Nonpositive sizes use pool 0.
func assignIndex(size int) uint {
	var offset uint
	if size > 0 {
		offset = uint(size - 1)
	}
	// Pool i holds 8 << i bytes. Shifting the offset by minPoolShift gives
	// the zero-based index of the last 8-byte block. Its bit length gives
	// the index of the smallest pool that fits the request.
	if thresholdShift <= 16 {
		// With a 64 KiB limit, uint16 holds every offset and lets Go
		// omit the bounds check on b.pools.
		return uint(bits.Len16(uint16(offset) >> minPoolShift))
	}
	return uint(bits.Len(offset >> minPoolShift))
}

var defaultBuffers = newDefaultBuffers()

func newDefaultBuffers() *Buffers {
	b := NewBuffers(pageSize)
	// Preallocate the chunks of the first table. Pools are still lazy.
	chunks := new([numChunks]poolChunk)
	for i := range b.tables[0].chunks {
		b.tables[0].chunks[i] = unsafe.Pointer(&chunks[i])
	}
	return b
}

// AssignPool assigns a fixed size bytes pool with the given size.
// It panics if rounding size up to a page boundary would overflow int.
func AssignPool(size int) *Pool {
	return defaultBuffers.AssignPool(size)
}

// GetBuffer returns a bytes from the pool with the given size.
func GetBuffer(size int) []byte {
	return defaultBuffers.GetBuffer(size)
}

// PutBuffer returns buf to an existing pool with matching capacity, if any.
func PutBuffer(buf []byte) {
	defaultBuffers.PutBuffer(buf)
}
