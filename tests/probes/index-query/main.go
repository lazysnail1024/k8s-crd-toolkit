package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/lazysnail1024/k8s-crd-toolkit/index"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func main() {
	if len(os.Args) != 4 {
		panic("usage: index-query <files> <limit> <queries>")
	}
	n, limit, queries := must(strconv.Atoi(os.Args[1])), must(strconv.Atoi(os.Args[2])), must(strconv.Atoi(os.Args[3]))
	if n < 1 || limit < 1 || queries < 1 {
		panic("positive integer arguments required")
	}
	idx, expected := must(index.New(index.Limits{Files: n + 1, Symbols: n + 1, References: 1, Bytes: 128 << 20})), make([]source.URI, min(n, limit))
	for j := range expected {
		expected[j] = source.URI(fmt.Sprintf("file:///fixture/%06d.yaml", j))
	}
	for _, j := range rand.New(rand.NewSource(19)).Perm(n) {
		must(idx.Commit(must(idx.Begin(source.URI(fmt.Sprintf("file:///fixture/%06d.yaml", j)), "one-scope", 1)), index.Facts{Symbols: []index.Symbol{{ID: "resource", Key: index.Key(fmt.Sprintf("key-%d", j)), Name: "match", Kind: "resource", Span: source.Span{End: 5}, Selection: source.Span{End: 5}}}}))
	}
	for range 2 {
		must(idx.Symbols("one-scope", "match", limit))
	}
	runtime.GC()
	var b, a runtime.MemStats
	runtime.ReadMemStats(&b)
	elapsed, correct := time.Duration(0), true
	for range queries {
		started := time.Now()
		res, err := idx.Symbols("one-scope", "match", limit)
		elapsed += time.Since(started)
		correct = correct && err == nil && res.Truncated == (n > limit) && len(res.Items) == len(expected)
		for k, it := range res.Items {
			correct = correct && k < len(expected) && it.URI == expected[k]
		}
		runtime.KeepAlive(res)
	}
	runtime.ReadMemStats(&a)
	runtime.KeepAlive(idx)
	if json.NewEncoder(os.Stdout).Encode(map[string]any{"n": n, "limit": limit, "queries": queries, "seed": 19, "correct": correct, "queryNanoseconds": int64(elapsed), "totalAllocBytes": a.TotalAlloc - b.TotalAlloc, "mallocs": a.Mallocs - b.Mallocs, "gcCycles": a.NumGC - b.NumGC, "GOMAXPROCS": runtime.GOMAXPROCS(0), "go": runtime.Version()}) != nil || !correct {
		os.Exit(1)
	}
}
