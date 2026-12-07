// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

// Package buffer implements a variable-sized bytes pool.
package buffer

import (
	"math/bits"
	"sync"
	"unsafe"
)

const (
	minPageSize    = int(unsafe.Sizeof(int(0)))
	minPoolShift   = 3
	thresholdShift = 16
	threshold      = 1 << thresholdShift
	numPools       = thresholdShift - minPoolShift + 1
	numBuckets     = 256
	pageSize       = 1024
)

// Buffers pools byte slices by capacity. Requests up to 64 KiB use power-of-two
// capacities starting at 8 bytes. Larger requests round up to a multiple of the page size.
type Buffers struct {
	pageSize int
	pools    [numPools]*Pool
	buckets  [numBuckets]bucket
}

type bucket struct {
	lock  sync.RWMutex
	pools map[int]*Pool
}

// Pool represents a fixed size bytes pool.
type Pool struct {
	size int
	pool *sync.Pool
}

// AlignedSize returns the aligned size.
func (p *Pool) AlignedSize() int {
	return p.size
}

// GetBuffer returns a buffer of the requested length. A nonpositive size
// returns the full buffer. Reused buffers may contain data from previous use.
func (p *Pool) GetBuffer(size int) (buf []byte) {
	buf = p.pool.Get().([]byte)
	if size > 0 {
		buf = buf[:size]
	}
	return
}

// PutBuffer returns buf to the pool if its capacity matches AlignedSize.
func (p *Pool) PutBuffer(buf []byte) {
	if cap(buf) == p.size {
		p.pool.Put(buf[:p.size])
	}
}

// NewBuffers creates a new Buffers with the given page size.
// It initializes each large-buffer shard map on first use.
func NewBuffers(pageSize int) *Buffers {
	b := new(Buffers)
	for i := range b.pools {
		alignedSize := uint(1) << uint(i+minPoolShift)
		b.pools[i] = &Pool{
			size: int(alignedSize),
			pool: &sync.Pool{New: func() interface{} {
				return make([]byte, alignedSize)
			}},
		}
	}
	if pageSize < minPageSize {
		b.pageSize = minPageSize
	} else {
		b.pageSize = pageSize
	}
	return b
}

// AssignPool assigns a fixed size bytes pool with the given size.
// It panics if rounding size up to a page boundary would overflow int.
func (b *Buffers) AssignPool(size int) *Pool {
	if size <= threshold {
		return b.pools[assignIndex(size)]
	}
	var alignedSize = size
	if size%b.pageSize > 0 {
		const maxInt = int(^uint(0) >> 1)
		alignedSize = size / b.pageSize * b.pageSize
		if alignedSize > maxInt-b.pageSize {
			panic("buffer: aligned size overflows int")
		}
		alignedSize += b.pageSize
	}
	m := &b.buckets[alignedSize/b.pageSize%numBuckets]
	var ok bool
	m.lock.RLock()
	var p *Pool
	if p, ok = m.pools[alignedSize]; ok {
		m.lock.RUnlock()
		return p
	}
	m.lock.RUnlock()
	m.lock.Lock()
	if p, ok = m.pools[alignedSize]; !ok {
		p = &Pool{
			pool: &sync.Pool{New: func() interface{} {
				return make([]byte, alignedSize)
			}},
			size: alignedSize,
		}
		if m.pools == nil {
			m.pools = make(map[int]*Pool)
		}
		m.pools[alignedSize] = p
	}
	m.lock.Unlock()
	return p
}

// GetBuffer returns a bytes from the pool with the given size.
func (b *Buffers) GetBuffer(size int) []byte {
	return b.AssignPool(size).GetBuffer(size)
}

// PutBuffer returns buf to the pool for its capacity, if that capacity is a pool size.
func (b *Buffers) PutBuffer(buf []byte) {
	if p := b.poolForReturn(cap(buf)); p != nil {
		p.PutBuffer(buf)
	}
}

func (b *Buffers) poolForReturn(capacity int) *Pool {
	if capacity > threshold && capacity%b.pageSize != 0 {
		return nil
	}
	return b.AssignPool(capacity)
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
	for i := range b.buckets {
		b.buckets[i].pools = make(map[int]*Pool)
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

// PutBuffer frees the bytes to the pool.
func PutBuffer(buf []byte) {
	defaultBuffers.PutBuffer(buf)
}
