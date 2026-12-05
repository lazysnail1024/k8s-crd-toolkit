package main

import (
	"encoding/json"
	"fmt"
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
func heap() uint64 {
	runtime.GC()
	var s runtime.MemStats
	runtime.ReadMemStats(&s)
	return s.HeapAlloc
}
func main() {
	if len(os.Args) != 2 {
		panic("usage: index-scope <positive file count>")
	}
	count := must(strconv.Atoi(os.Args[1]))
	if count < 1 {
		panic("positive file count required")
	}
	baseline, idx, started := heap(), must(index.New(index.Limits{Files: count, Symbols: count, References: 1, Bytes: 1 << 30})), time.Now()
	for n := range count {
		name := fmt.Sprintf("file:///item-%08d.yaml", n)
		must(idx.Commit(must(idx.Begin(source.URI(name), "partition", 1)), index.Facts{Symbols: []index.Symbol{{ID: "root", Key: index.Key(name), Name: "item", Kind: "symbol", Span: source.Span{End: 4}, Selection: source.Span{End: 4}}}}))
	}
	buildNs, committed, started := time.Since(started).Nanoseconds(), heap(), time.Now()
	for n := range count {
		must(idx.Begin(source.URI(fmt.Sprintf("file:///item-%08d.yaml", n)), "partition", 2))
	}
	pendingNs, pending, started, valid := time.Since(started).Nanoseconds(), heap(), time.Now(), true
	for range 100000 {
		_, st := idx.Definitions("partition", "unknown")
		valid = valid && st.Pending == count
	}
	queryNs := time.Since(started).Nanoseconds()
	runtime.KeepAlive(idx)
	if !valid || json.NewEncoder(os.Stdout).Encode(map[string]any{"files": count, "committedHeap": int64(committed) - int64(baseline), "pendingHeap": int64(pending) - int64(baseline), "buildNs": buildNs, "pendingNs": pendingNs, "stateQueries": 100000, "stateQueryNs": queryNs}) != nil {
		os.Exit(1)
	}
}
