# buffer
[![PkgGoDev](https://pkg.go.dev/badge/github.com/hslam/buffer)](https://pkg.go.dev/github.com/hslam/buffer)
[![Build Status](https://github.com/hslam/buffer/workflows/build/badge.svg)](https://github.com/hslam/buffer/actions)
[![codecov](https://codecov.io/gh/hslam/buffer/branch/master/graph/badge.svg)](https://codecov.io/gh/hslam/buffer)
[![Go Report Card](https://goreportcard.com/badge/github.com/hslam/buffer)](https://goreportcard.com/report/github.com/hslam/buffer)
[![LICENSE](https://img.shields.io/github/license/hslam/buffer.svg?style=flat-square)](https://github.com/hslam/buffer/blob/master/LICENSE)

Package buffer implements a variable-sized bytes pool.

## Get started

### Install

Requires Go 1.17 or later.

```
go get github.com/hslam/buffer
```
### Import
```
import "github.com/hslam/buffer"
```
### Usage
#### Simple Example
```go
package main

import (
	"github.com/hslam/buffer"
)

func main() {
	buf := buffer.GetBuffer(1024)
	buffer.PutBuffer(buf)
}
```

#### Example
```go
package main

import (
	"github.com/hslam/buffer"
)

func main() {
	buffers := buffer.NewBuffers(1024)
	size := 65536

	buf := buffers.GetBuffer(size)
	buffers.PutBuffer(buf)

	p := buffers.AssignPool(size)
	buf = p.GetBuffer(size)
	p.PutBuffer(buf)
}
```

### Benchmark

```console
$ go version
go version go1.26.3 darwin/arm64
$ go test -bench=. -benchmem -benchtime=10s -timeout 30m
goos: darwin
goarch: arm64
pkg: github.com/hslam/buffer
cpu: Apple M5 Pro
BenchmarkAssignPool-15              1000000000  0.9080 ns/op  0 B/op  0 allocs/op
BenchmarkAssignSizedPool-15         1000000000   2.193 ns/op  0 B/op  0 allocs/op
BenchmarkBuffers-15                 1000000000   6.678 ns/op  0 B/op  0 allocs/op
BenchmarkBuffersParallel/4KiB-15    1000000000  0.6932 ns/op  0 B/op  0 allocs/op
BenchmarkBuffersParallel/64KiB-15   1000000000  0.5676 ns/op  0 B/op  0 allocs/op
BenchmarkBuffersParallel/128KiB-15  1000000000  0.7492 ns/op  0 B/op  0 allocs/op
BenchmarkSizedBuffer-15             1000000000   4.607 ns/op  0 B/op  0 allocs/op
PASS
ok  github.com/hslam/buffer  19.657s
```

## License
This package is licensed under a MIT license (Copyright (c) 2021 Meng Huang)

## Author
buffer was written by Meng Huang.


