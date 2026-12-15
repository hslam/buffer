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
	numChunks      = 256
	poolsPerChunk  = 32
	pageSize       = 1024
)

// Buffers pools byte slices by capacity. Use NewBuffers to initialize it.
// Requests up to 64 KiB use power-of-two capacities starting at 8 bytes.
// For larger requests, Buffers rounds the capacity up to a multiple of the page size.
//
// A two-level table indexes 8192 consecutive page-aligned capacities,
// starting at the first multiple of the page size above 64 KiB.
// The package-level functions use 1 KiB pages, so the table covers
// capacities from 65 KiB through 8256 KiB. With 128 KiB pages, it covers
// 128 KiB through 1 GiB. Pools for capacities beyond the table's range
// are stored in a sync.Map.
type Buffers struct {
	pageSize  int
	pageShift uint // zero for page sizes that aren't powers of two
	pageBase  uint // whole pages up to threshold
	fastLimit uint // inclusive request limit for indexed lookups, clamped to MaxInt
	pools     [numPools]*Pool
	chunks    [numChunks]unsafe.Pointer // *poolChunk
	overflow  sync.Map                  // aligned size -> *Pool beyond the indexed range
}

// Each chunk and pool slot is set once and never replaced. If a CAS fails,
// another caller has already published the pointer we need.
type poolChunk [poolsPerChunk]unsafe.Pointer // *Pool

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

// NewBuffers returns a Buffers instance with the given page size in bytes.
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
	b.pageSize = pageSize
	if pageSize&(pageSize-1) == 0 {
		b.pageShift = uint(bits.TrailingZeros64(uint64(pageSize)))
	}
	b.pageBase = threshold / uint(pageSize)
	// The last indexed page may exceed the largest representable request.
	const maxInt = ^uint(0) >> 1
	lastPage := b.pageBase + numChunks*poolsPerChunk
	if lastPage > maxInt/uint(pageSize) {
		b.fastLimit = maxInt
	} else {
		b.fastLimit = lastPage * uint(pageSize)
	}
	entries := new([numPools]poolEntry)
	for i := range b.pools {
		b.pools[i] = entries[i].initPool(smallPoolConfigs[i])
	}
}

// AssignPool assigns a fixed size bytes pool with the given size.
// It panics if rounding size up to a page boundary would overflow int.
func (b *Buffers) AssignPool(size int) *Pool {
	if size <= threshold {
		return b.pools[assignIndex(size)]
	}
	if uint(size-1) >= b.fastLimit {
		return b.overflowPool(size)
	}
	index := b.largePoolIndex(size)
	if p := b.lookupLargePool(index); p != nil {
		return p
	}
	return b.largePool(index)
}

// largePoolIndex maps the page containing byte size-1 to a zero-based slot.
// The caller must ensure size > threshold.
func (b *Buffers) largePoolIndex(size int) uint {
	var page uint
	if b.pageShift != 0 {
		page = uint(size-1) >> b.pageShift
	} else {
		page = uint(size-1) / uint(b.pageSize)
	}
	return page - b.pageBase
}

// lookupLargePool requires an index within the table.
func (b *Buffers) lookupLargePool(index uint) *Pool {
	chunk := (*poolChunk)(atomic.LoadPointer(&b.chunks[index/poolsPerChunk]))
	if chunk == nil {
		return nil
	}
	return (*Pool)(atomic.LoadPointer(&chunk[index%poolsPerChunk]))
}

// overflowPool handles sizes beyond fastLimit without a table index.
// The caller must ensure size > threshold and uint(size-1) >= b.fastLimit.
func (b *Buffers) overflowPool(size int) *Pool {
	const maxInt = int(^uint(0) >> 1)
	var alignedSize int
	if b.pageShift != 0 {
		alignedSize = (size - 1) &^ (b.pageSize - 1)
	} else {
		alignedSize = int(uint(size-1)/uint(b.pageSize)) * b.pageSize
	}
	if alignedSize > maxInt-b.pageSize {
		panic("buffer: aligned size overflows int")
	}
	alignedSize += b.pageSize
	if p, ok := b.overflow.Load(alignedSize); ok {
		return p.(*Pool)
	}
	p, _ := b.overflow.LoadOrStore(alignedSize, newPool(alignedSize))
	return p.(*Pool)
}

// largePool finds or creates a pool for an empty indexed slot.
func (b *Buffers) largePool(index uint) *Pool {
	const maxInt = int(^uint(0) >> 1)
	// The page starts at or before size-1, but its end may overflow int.
	alignedSize := int(index+b.pageBase) * b.pageSize
	if alignedSize > maxInt-b.pageSize {
		panic("buffer: aligned size overflows int")
	}
	alignedSize += b.pageSize
	chunkSlot := &b.chunks[index/poolsPerChunk]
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
	if uint(size-1) >= b.fastLimit {
		return b.overflowPool(size).GetBuffer(size)
	}
	index := b.largePoolIndex(size)
	p := b.lookupLargePool(index)
	if p == nil {
		p = b.largePool(index)
	}
	return p.GetBuffer(size)
}

// PutBuffer returns buf to an existing pool with matching capacity, if any.
func (b *Buffers) PutBuffer(buf []byte) {
	var p *Pool
	if capacity := cap(buf); capacity <= threshold {
		p = b.pools[assignIndex(capacity)]
	} else if uint(capacity-1) < b.fastLimit {
		// Pool.PutBuffer checks the exact capacity before accepting the buffer.
		p = b.lookupLargePool(b.largePoolIndex(capacity))
	} else if !b.pageAligned(capacity) {
		return
	} else if pool, ok := b.overflow.Load(capacity); ok {
		p = pool.(*Pool)
	}
	if p != nil {
		p.PutBuffer(buf)
	}
}

// Only page-aligned capacities can be keys in overflow.
func (b *Buffers) pageAligned(capacity int) bool {
	if b.pageShift != 0 {
		return capacity&(b.pageSize-1) == 0
	}
	return b.pageSize != 0 && capacity%b.pageSize == 0
}

// assignIndex returns the small-pool index for size. The caller must ensure size <= threshold.
func assignIndex(size int) uint {
	if size <= 1<<minPoolShift {
		return 0
	}
	return uint(bits.Len(uint(size-1)) - minPoolShift)
}

var defaultBuffers = newDefaultBuffers()

func newDefaultBuffers() *Buffers {
	b := NewBuffers(pageSize)
	// Preallocate the default index in one block. Pools are still lazy.
	chunks := new([numChunks]poolChunk)
	for i := range b.chunks {
		b.chunks[i] = unsafe.Pointer(&chunks[i])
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
