// Copyright (c) 2021 Meng Huang (mhboy@outlook.com)
// This package is licensed under a MIT license that can be found in the LICENSE file.

//go:build benchnewbuffers

package buffer

import (
	"runtime"
	"testing"
)

// BenchmarkNewBuffers measures the cost of creating a Buffers instance.
// It is opt-in because callers typically create one instance and reuse it.
//
//	go test -tags=benchnewbuffers -run='^$' -bench=NewBuffers -benchmem
func BenchmarkNewBuffers(b *testing.B) {
	b.Run("Local", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			// When NewBuffers is inlined, the Buffers struct can stay on the stack.
			runtime.KeepAlive(NewBuffers(pageSize))
		}
	})
	b.Run("Retained", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			// Storing the pointer in buffersSink forces the Buffers struct onto the heap.
			buffersSink = NewBuffers(pageSize)
		}
	})
}
