package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lazysnail1024/k8s-crd-toolkit/index"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/workspace"
)

var workspaceEvidence = map[string]any{}

type (
	observedScan struct {
		files                     []string
		issues, visited, maxBatch int
		done, complete            bool
		err                       error
	}
	cancelAfterChecks struct {
		context.Context
		cancel    context.CancelFunc
		remaining int
	}
)

func (c *cancelAfterChecks) Err() error {
	if c.remaining--; c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}
func workspaceCases() {
	for _, fn := range []func(){documentCases, documentDiscardCases, documentLimitCases, queueCases, queueFairnessCases, queueCoordinationCases, workQueueCases, membershipCases, scannerCases, scannerFailureCases, scannerInteractionCases, scannerLifecycleCases, scannerPromotionCases} {
		fn()
	}
	workspaceEvidence["platform"] = runtime.GOOS + "/" + runtime.GOARCH
	check("workspace-evidence-written", emitErr(workspaceEvidence))
}
func consumerDocuments(name string, limits workspace.DocumentLimits) *workspace.Documents {
	return rec(workspace.NewDocuments(limits))(name + "-new")
}
func consumerWorkQueue(ready, out int) *workspace.WorkQueue {
	return rec(workspace.NewWorkQueue(ready, out))(fmt.Sprintf("workqueue-new-%d-%d", ready, out))
}
func j(u source.URI, p workspace.Priority) workspace.Job { return workspace.Job{URI: u, Priority: p} }
func fixtureDirectory(name string) string {
	return rec(os.MkdirTemp("", "toolkit-"+name+"-"))(name + "-fixture-directory")
}
func writeFixture(root, rel, text string) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(text), 0600)
}
func makeNoise(root, pattern, text string, n int) bool {
	ok := true
	for i := range n {
		ok = writeFixture(root, fmt.Sprintf(pattern, i), text) == nil && ok
	}
	return ok
}
func yamlScanner(root string, maxDirs int) (*workspace.Scanner, error) {
	return workspace.NewScanner([]string{root}, workspace.ScanOptions{Extensions: []string{".yaml", ".yml"}, ExcludeDirs: []string{"vendor", ".git"}, MaxDirectories: maxDirs})
}
func drainScanner(s *workspace.Scanner, maxWork int) (obs observedScan) {
	for range 20000 {
		b, err := s.Next(context.Background(), maxWork)
		obs.files, obs.issues, obs.visited, obs.maxBatch = append(obs.files, b.Files...), obs.issues+len(b.Issues), obs.visited+b.Visited, max(obs.maxBatch, b.Visited)
		if err != nil || b.Done {
			obs.done, obs.complete, obs.err = b.Done, b.Complete, err
			return obs
		}
	}
	obs.err = fmt.Errorf("scanner did not finish")
	return obs
}
func readForConsumer(ctx context.Context, d *workspace.Documents, uri source.URI, file string, maxBytes int64, reads *int) (source.Snapshot, error) {
	t, err := d.BeginRead(uri)
	if errors.Is(err, workspace.ErrOverlay) {
		if s, ok := d.Snapshot(uri); ok {
			return s, nil
		}
		return source.Snapshot{}, errors.New("overlay disappeared")
	}
	if err != nil {
		return source.Snapshot{}, err
	}
	defer d.DiscardRead(t)
	if err = ctx.Err(); err != nil {
		return source.Snapshot{}, err
	}
	*reads++
	f, err := os.Open(file)
	if err != nil {
		return source.Snapshot{}, err
	}
	text, rErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err = errors.Join(rErr, f.Close(), ctx.Err()); err != nil {
		return source.Snapshot{}, err
	}
	if int64(len(text)) > maxBytes {
		return source.Snapshot{}, workspace.ErrLimit
	}
	return d.PublishRead(t, string(text))
}
func documentCases() {
	d, uri := consumerDocuments("documents", workspace.DocumentLimits{Entries: 16, FileBytes: 4096, OpenBytes: 8192}), source.URI("file:///document.yaml")
	dt, opened := rec(d.BeginRead(uri))("disk-ticket-created"), rec(d.Open(uri, "name: unsaved\n"))("overlay-opened")
	chk(kv{"overlay-open-bytes", d.OpenBytes() == len(opened.Text())}, kv{"disk-result-cannot-overwrite-overlay", isErr(d.PublishRead(dt, "name: disk\n"))(workspace.ErrStale)}, kv{"overlay-prevents-disk-read", isErr(d.BeginRead(uri))(workspace.ErrOverlay)})
	d.Invalidate(uri)
	cur, found := d.Snapshot(uri)
	changed, err := d.Change(uri, opened.Revision(), []source.Change{{Range: source.Span{Start: 6, End: 13}, Text: "edited"}})
	chk(kv{"disk-event-keeps-overlay", found && cur.Text() == "name: unsaved\n" && cur.Revision() == opened.Revision()}, kv{"overlay-versioned-change", err == nil && changed.Text() == "name: edited\n" && changed.Revision() > opened.Revision()}, kv{"overlay-change-replaces-byte-charge", d.OpenBytes() == len(changed.Text())}, kv{"old-overlay-revision-rejected", isErr(d.Change(uri, opened.Revision(), []source.Change{{Text: "stale"}}))(workspace.ErrStale)})
	eBad := snd(d.Change(uri, changed.Revision(), []source.Change{{Range: source.Span{End: 1}, Text: "x"}, {Range: source.Span{Start: 100, End: 101}, Text: "y"}}))
	cur, found = d.Snapshot(uri)
	chk(kv{"invalid-overlay-batch-atomic", eBad != nil && found && cur.Text() == "name: edited\n" && cur.Revision() == changed.Revision()}, kv{"rejected-overlay-change-keeps-byte-charge", d.OpenBytes() == len(changed.Text())}, kv{"overlay-close", d.Close(uri)}, kv{"overlay-close-releases-byte-charge", d.OpenBytes() == 0}, kv{"close-does-not-restore-cached-disk", !snd(d.Snapshot(uri))})
	old, newer := rec(d.BeginRead(uri))("closed-document-new-read"), rec(d.BeginRead(uri))("replacement-read-ticket")
	check("superseded-read-rejected", isErr(d.PublishRead(old, "obsolete"))(workspace.ErrStale))
	disk, err := d.PublishRead(newer, "name: current-disk\n")
	chk(kv{"latest-disk-read-published", err == nil && disk.Text() == "name: current-disk\n" && disk.Revision() > changed.Revision()}, kv{"closed-disk-text-not-retained", !snd(d.Snapshot(uri))}, kv{"disk-read-does-not-charge-open-bytes", d.OpenBytes() == 0}, kv{"read-ticket-cannot-replay", isErr(d.PublishRead(newer, "replayed"))(workspace.ErrStale)})
	beforeEv := rec(d.BeginRead(uri))("read-before-event")
	d.Invalidate(uri)
	beforeRe := rec(d.BeginRead(uri))("read-before-reopen")
	rec(d.Open(uri, "new lifetime"))("overlay-reopen")
	d.Close(uri)
	other := consumerDocuments("other-documents", workspace.DocumentLimits{Entries: 4, FileBytes: 4096, OpenBytes: 8192})
	foreign := rec(d.BeginRead("file:///same.yaml"))("foreign-ticket-created")
	rec(other.BeginRead("file:///same.yaml"))("foreign-ticket-target-created")
	chk(kv{"disk-event-invalidates-ticket", isErr(d.PublishRead(beforeEv, "stale-event-result"))(workspace.ErrStale)}, kv{"reopened-document-rejects-old-ticket", isErr(d.PublishRead(beforeRe, "old lifetime"))(workspace.ErrStale)}, kv{"cross-document-store-ticket-rejected", isErr(other.PublishRead(foreign, "wrong store"))(workspace.ErrStale)}, kv{"invalid-overlay-utf8-rejected", snd(d.Open("file:///invalid-utf8.yaml", "\xff")) != nil}, kv{"empty-document-uri-rejected", snd(d.Open("", "empty uri")) != nil})
}
func documentDiscardCases() {
	lim, uri := workspace.DocumentLimits{Entries: 1, FileBytes: 4096, OpenBytes: 4096}, source.URI("file:///discard.yaml")
	d := consumerDocuments("discard-reads", lim)
	old, e1 := d.BeginRead(uri)
	newer, e2 := d.BeginRead(uri)
	disc := d.DiscardRead(old)
	cur, err := d.PublishRead(newer, "newest disk text")
	chk(kv{"cancelled-old-read-keeps-new-ticket", e1 == nil && e2 == nil && !disc && err == nil && cur.Text() == "newest disk text"}, kv{"consumed-read-discard-is-noop", !d.DiscardRead(newer)})
	own := rec(d.BeginRead(uri))("self-cancel-read-created")
	chk(kv{"outstanding-read-uses-entry", isErr(d.BeginRead("file:///next.yaml"))(workspace.ErrLimit)}, kv{"own-read-discarded", d.DiscardRead(own)})
	next := rec(d.BeginRead("file:///next.yaml"))("self-cancel-releases-entry")
	check("self-cancel-followup-cleanup", d.DiscardRead(next))
	recreated := rec(d.BeginRead(uri))("same-uri-after-discard-created")
	disc = d.DiscardRead(own)
	cur, err = d.PublishRead(recreated, "after cancellation")
	beforeOpen, opened := rec(d.BeginRead(uri))("read-before-overlay-discard"), rec(d.Open(uri, "unsaved overlay"))("overlay-before-discard-created")
	disc2 := d.DiscardRead(beforeOpen)
	cur2, found := d.Snapshot(uri)
	chk(kv{"repeated-discard-cannot-cancel-recreated-read", !disc && err == nil && cur.Text() == "after cancellation"}, kv{"discard-keeps-authoritative-overlay", !disc2 && found && cur2.Text() == opened.Text() && cur2.Revision() == opened.Revision()}, kv{"zero-read-discard-is-noop", !d.DiscardRead(workspace.ReadTicket{})}, kv{"discard-overlay-closed", d.Close(uri)})
	first, second := consumerDocuments("discard-first-store", lim), consumerDocuments("discard-second-store", lim)
	foreign, ef := first.BeginRead(uri)
	local, el := second.BeginRead(uri)
	disc = second.DiscardRead(foreign)
	c2, eLoc := second.PublishRead(local, "local result")
	c1, eFor := first.PublishRead(foreign, "foreign result")
	root, reads := fixtureDirectory("discard-failures"), 0
	defer os.RemoveAll(root)
	chk(kv{"cross-store-discard-cannot-cancel-local-read", ef == nil && el == nil && !disc && eLoc == nil && c2.Text() == "local result"}, kv{"cross-store-discard-keeps-source-read", eFor == nil && c1.Text() == "foreign result"}, kv{"bounded-read-fixture-created", writeFixture(root, "large", strings.Repeat("x", 4097)) == nil})
	for _, tc := range []struct {
		ctx          context.Context
		u, f, ec, rc string
		ok           func(error) bool
	}{{context.Background(), "file:missing", "missing", "consumer-read-error-reported", "consumer-read-error-releases-own-ticket", os.IsNotExist}, {canceledCtx(), "file:cancelled", "missing", "consumer-read-cancellation-reported", "consumer-cancellation-releases-own-ticket", func(e error) bool { return errors.Is(e, context.Canceled) }}, {context.Background(), "file:oversized", "large", "consumer-read-bounded-before-publish", "bounded-read-failure-releases-own-ticket", func(e error) bool { return errors.Is(e, workspace.ErrLimit) }}} {
		err := snd(readForConsumer(tc.ctx, d, source.URI(tc.u), filepath.Join(root, tc.f), 4096, &reads))
		t, te := d.BeginRead(source.URI(tc.u + "-after"))
		chk(kv{tc.ec, tc.ok(err)}, kv{tc.rc, te == nil && d.DiscardRead(t)})
	}
}
func documentLimitCases() {
	check("zero-document-limits-rejected", snd(workspace.NewDocuments(workspace.DocumentLimits{})) != nil)
	d := consumerDocuments("document-limit", workspace.DocumentLimits{Entries: 4, FileBytes: 16, OpenBytes: 20})
	first := rec(d.Open("file:///first", "abcdefghijklmnop"))("document-file-byte-boundary")
	rec(d.Open("file:///second", "1234"))("document-open-byte-boundary")
	chk(kv{"document-open-byte-limit", isErr(d.Open("file:///third", "x"))(workspace.ErrLimit)}, kv{"rejected-open-does-not-charge-bytes", d.OpenBytes() == 20})
	eCh := snd(d.Change("file:///first", first.Revision(), []source.Change{{Range: source.Span{Start: 16, End: 16}, Text: "q"}}))
	cur, found := d.Snapshot("file:///first")
	chk(kv{"document-file-limit-atomic", errors.Is(eCh, workspace.ErrLimit) && found && cur.Text() == first.Text() && cur.Revision() == first.Revision()}, kv{"document-limit-release", d.Close("file:///second")}, kv{"closing-one-buffer-keeps-other-charge", d.OpenBytes() == 16})
	rec(d.Open("file:///third", "x"))("document-limit-recovers")
	t := rec(d.BeginRead("file:///oversized"))("oversized-read-ticket")
	entries := consumerDocuments("document-entry-limit", workspace.DocumentLimits{Entries: 1, FileBytes: 16, OpenBytes: 32})
	rec(entries.Open("file:///one", "a"))("document-entry-limit-first")
	chk(kv{"recovered-open-charged-once", d.OpenBytes() == 17}, kv{"disk-read-byte-limit", isErr(d.PublishRead(t, strings.Repeat("x", 17)))(workspace.ErrLimit)}, kv{"document-entry-limit-explicit", isErr(entries.Open("file:///two", "b"))(workspace.ErrLimit)})
}
func queueCases() {
	check("zero-queue-capacity-rejected", snd(workspace.NewQueue(0)) != nil)
	q := rec(workspace.NewQueue(2))("queue-created")
	chk(kv{"queue-background-added", q.Put(j("file:///current", workspace.Background)) == nil}, kv{"queue-related-added", q.Put(j("file:///other", workspace.Related)) == nil}, kv{"queue-promotion-at-capacity", q.Put(j("file:///current", workspace.Current)) == nil && q.Len() == 2}, kv{"queue-coalesces-uri", q.Put(j("file:///current", workspace.Background)) == nil && q.Len() == 2}, kv{"queue-repeated-notification-is-idempotent", q.Put(j("file:///current", workspace.Current)) == nil && q.Len() == 2}, kv{"queue-full-explicit", errors.Is(q.Put(j("file:///overflow", workspace.Background)), workspace.ErrLimit) && q.Len() == 2})
	job, found := q.Pop()
	q.Remove("file:///other")
	chk(kv{"queue-current-priority-preserved", found && job.URI == "file:///current" && job.Priority == workspace.Current}, kv{"queue-remove-clears-pending", !snd(q.Pop()) && q.Len() == 0}, kv{"queue-rejects-empty-uri", q.Put(j("", workspace.Current)) != nil}, kv{"queue-rejects-invalid-priority", q.Put(j("file:///invalid", 3)) != nil})
}
func queueFairnessCases() {
	q, counts, valid := rec(workspace.NewQueue(3))("fair-queue-created"), map[workspace.Priority]int{}, true
	for _, job := range []workspace.Job{j("file:///current", workspace.Current), j("file:///related", workspace.Related), j("file:///background", workspace.Background)} {
		check("fair-queue-input-"+string(job.URI), q.Put(job) == nil)
	}
	for range 26 {
		job, ok := q.Pop()
		counts[job.Priority]++
		valid = ok && q.Put(job) == nil && valid
	}
	chk(kv{"background-progress-under-continuous-edits", valid && counts[workspace.Background] >= 2}, kv{"related-progress-under-continuous-edits", valid && counts[workspace.Related] >= 8}, kv{"current-work-retains-majority", valid && counts[workspace.Current] >= 16})
	workspaceEvidence["queueServiceCounts"] = map[string]int{"current": counts[workspace.Current], "related": counts[workspace.Related], "background": counts[workspace.Background]}
}
func workQueueCases() {
	for _, lim := range [][2]int{{0, 1}, {1, 0}, {2, 1}} {
		check(fmt.Sprintf("workqueue-invalid-limits-%v", lim), snd(workspace.NewWorkQueue(lim[0], lim[1])) != nil)
	}
	q := consumerWorkQueue(1, 4)
	for _, job := range []workspace.Job{j("file:background-a", workspace.Background), j("file:related", workspace.Related), j("file:background-b", workspace.Background), j("file:foreground", workspace.Current)} {
		check("workqueue-admitted-"+string(job.URI), q.Put(job) == nil)
	}
	chk(kv{"workqueue-bounds-ready-not-notifications", q.Len() == 1 && q.Backlog() == 3}, kv{"workqueue-overflow-retains-highest-priority", q.Put(j("file:related", workspace.Background)) == nil}, kv{"workqueue-outstanding-limit-explicit", errors.Is(q.Put(j("file:over-limit", workspace.Current)), workspace.ErrLimit)}, kv{"workqueue-invalid-uri", q.Put(workspace.Job{}) != nil}, kv{"workqueue-invalid-priority", q.Put(j("file:bad-priority", 3)) != nil})
	var order []source.URI
	for range 4 {
		if t, ok := q.Pop(); ok {
			order = append(order, t.URI)
			check("workqueue-completed-"+string(t.URI), q.Complete(t))
		}
	}
	chk(kv{"workqueue-overflow-priority-and-fifo", reflect.DeepEqual(order, []source.URI{"file:foreground", "file:related", "file:background-a", "file:background-b"})}, kv{"workqueue-complete-releases-capacity", q.Len() == 0 && q.Backlog() == 0 && q.Put(j("file:next", 0)) == nil})
	q, uri := consumerWorkQueue(1, 2), source.URI("file:edited-during-analysis")
	check("workqueue-initial-input", q.Put(j(uri, workspace.Background)) == nil)
	first, ok := q.Pop()
	check("workqueue-dispatch-reserves-uri", ok && q.Pending(uri) && q.Running(uri) && !q.Waiting(uri))
	for _, p := range []workspace.Priority{workspace.Related, workspace.Current, workspace.Background} {
		check(fmt.Sprintf("workqueue-inflight-notification-%d", p), q.Put(j(uri, p)) == nil)
	}
	chk(kv{"workqueue-running-not-dispatched-twice", !snd(q.Pop()) && q.Waiting(uri) && q.Backlog() == 1}, kv{"workqueue-first-completion-accepted", q.Complete(first)})
	next, ok := q.Pop()
	chk(kv{"workqueue-running-update-survives-completion", ok && next.URI == uri && next.Priority == workspace.Current}, kv{"workqueue-old-completion-cannot-release-next-run", !q.Complete(first) && q.Running(uri)}, kv{"workqueue-cross-owner-completion-rejected", !consumerWorkQueue(1, 1).Complete(next) && q.Running(uri)}, kv{"workqueue-followup-completes", q.Complete(next) && !q.Pending(uri)}, kv{"workqueue-zero-completion-rejected", !q.Complete(workspace.WorkTicket{})})
	q, uri = consumerWorkQueue(1, 1), "file:removed-recreated"
	check("workqueue-before-removal", q.Put(j(uri, workspace.Background)) == nil)
	old, ok := q.Pop()
	q.Remove(uri)
	chk(kv{"workqueue-removal-run-started", ok}, kv{"workqueue-retired-run-keeps-bounded-reservation", q.Pending(uri) && q.Running(uri) && !q.Waiting(uri) && errors.Is(q.Put(j("file:unrelated", 0)), workspace.ErrLimit)}, kv{"workqueue-recreation-admitted", q.Put(j(uri, workspace.Current)) == nil}, kv{"workqueue-recreated-uri-waits-for-retired-worker", !snd(q.Pop())}, kv{"workqueue-retired-completion-only-releases-reservation", !q.Complete(old) && q.Waiting(uri) && !q.Running(uri)})
	recT, ok := q.Pop()
	chk(kv{"workqueue-recreated-notification-preserved", ok && recT.URI == uri && recT.Priority == workspace.Current}, kv{"workqueue-retired-replay-cannot-complete-recreation", !q.Complete(old) && q.Running(uri)}, kv{"workqueue-recreated-completes", q.Complete(recT)}, kv{"workqueue-retired-capacity-released", q.Put(j("file:unrelated", 0)) == nil})
	q.Remove("file:unrelated")
	check("workqueue-remove-waiting-clears-obligation", !q.Pending("file:unrelated") && q.Len() == 0 && q.Backlog() == 0)
	q = consumerWorkQueue(1, 2)
	check("workqueue-retired-extra-initial", q.Put(j("file:old", 0)) == nil)
	old, ok = q.Pop()
	q.Remove("file:old")
	chk(kv{"workqueue-retired-extra-running", ok}, kv{"workqueue-retired-extra-allows-replacement-file", q.Put(j("file:new", 0)) == nil}, kv{"workqueue-true-limit-keeps-accepted-obligations", errors.Is(q.Put(j("file:overflow", 0)), workspace.ErrLimit) && q.Running("file:old") && q.Waiting("file:new") && !q.Pending("file:overflow")}, kv{"workqueue-retired-extra-released", !q.Complete(old)})
	next, ok = q.Pop()
	chk(kv{"workqueue-accepted-file-survives-limit", ok && next.URI == "file:new" && q.Complete(next)}, kv{"workqueue-rejected-event-can-retry", q.Put(j("file:overflow", 0)) == nil})
	for _, ready := range []int{1, 2} {
		fq, valid, counts, lastBg := consumerWorkQueue(ready, 3), true, [3]int{}, -1
		for _, job := range []workspace.Job{j("file:continuous-current", workspace.Current), j("file:continuous-related", workspace.Related), j("file:continuous-background", workspace.Background)} {
			valid = fq.Put(job) == nil && valid
		}
		for n := range 52 {
			t, ok := fq.Pop()
			if !ok {
				valid = false
				break
			}
			if counts[t.Priority]++; t.Priority == workspace.Background {
				valid, lastBg = n-lastBg <= 13 && valid, n
			}
			valid = fq.Put(j(t.URI, t.Priority)) == nil && fq.Complete(t) && fq.Len() <= ready && valid
		}
		check(fmt.Sprintf("workqueue-small-ready-fairness-%d", ready), valid && counts == [3]int{32, 16, 4})
		workspaceEvidence[fmt.Sprintf("workQueueServiceReady%d", ready)] = counts
	}
	wq := consumerWorkQueue(2, 2)
	check("workqueue-wake-two-inputs", wq.Put(j("file:wake-a", 0)) == nil && wq.Put(j("file:wake-b", 0)) == nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	started, release, done, seen := make(chan workspace.WorkTicket, 2), make(chan struct{}), make(chan struct{}), map[source.URI]bool{}
	go func() {
		parallel(2, func(int) {
			select {
			case <-ctx.Done():
			case <-wq.Wake():
				if t, ok := wq.Pop(); ok {
					defer wq.Complete(t)
					started <- t
					<-release
				}
			}
		})
		close(done)
	}()
	for len(seen) < 2 && ctx.Err() == nil {
		select {
		case t := <-started:
			seen[t.URI] = true
		case <-ctx.Done():
		}
	}
	check("workqueue-coalesced-wake-serves-two-workers", len(seen) == 2 && wq.Running("file:wake-a") && wq.Running("file:wake-b"))
	close(release)
	cancel()
	<-done
	cq, cctx, ccancel := consumerWorkQueue(2, 32), context.Background(), context.CancelFunc(nil)
	cctx, ccancel = context.WithTimeout(cctx, 5*time.Second)
	var mu sync.Mutex
	var invalid atomic.Bool
	lock := func(fn func()) { mu.Lock(); fn(); mu.Unlock() }
	failIf := func(bad bool) {
		if bad {
			invalid.Store(true)
		}
	}
	accepted, completed, active, wDone := map[source.URI]int{}, map[source.URI]int{}, map[source.URI]int{}, make(chan struct{})
	go func() {
		parallel(4, func(int) {
			for cctx.Err() == nil {
				if t, ok := cq.Pop(); !ok {
					select {
					case <-cctx.Done():
					case <-cq.Wake():
					}
					continue
				} else {
					var ver int
					lock(func() { active[t.URI]++; failIf(active[t.URI] != 1); ver = accepted[t.URI] })
					runtime.Gosched()
					lock(func() { active[t.URI]--; completed[t.URI] = max(completed[t.URI], ver) })
					failIf(!cq.Complete(t))
				}
			}
		})
		close(wDone)
	}()
	parallel(4, func(p int) {
		for n := range 256 {
			uri := source.URI(fmt.Sprintf("file:concurrent-%02d", (n*7+p*3)%32))
			lock(func() { accepted[uri]++; failIf(cq.Put(j(uri, workspace.Priority((n+p)%3))) != nil) })
			runtime.Gosched()
		}
	})
	drained := false
	for !drained && cctx.Err() == nil {
		lock(func() {
			drained = len(completed) == len(accepted)
			for uri, ver := range accepted {
				drained = completed[uri] == ver && !cq.Pending(uri) && drained
			}
		})
		if !drained {
			time.Sleep(time.Millisecond)
		}
	}
	ccancel()
	<-wDone
	chk(kv{"workqueue-concurrent-inputs-all-observed", drained && !invalid.Load()}, kv{"workqueue-concurrent-drain-releases-all-work", cq.Len() == 0 && cq.Backlog() == 0})
	workspaceEvidence["workQueueConcurrent"] = map[string]int{"workers": 4, "producers": 4, "uris": len(accepted), "notifications": 1024}
}
func membershipCases() {
	var m, other workspace.Membership
	initObs, old := m.Observe(), m.Start()
	known := map[string]workspace.Observation{"removed": m.Observe(), "retained": m.Observe()}
	chk(kv{"membership-before-first-pass-safe", !m.Seen(initObs) && !(workspace.ScanPass{}).Missing(initObs)}, kv{"membership-first-pass-finished", m.Finish(old, true)})
	failed := m.Start()
	known["retained"] = m.Observe()
	chk(kv{"membership-active-pass-cannot-delete", !failed.Missing(known["removed"])}, kv{"membership-failed-pass-cannot-delete", !m.Finish(failed, false) && !failed.Missing(known["removed"]) && !m.Finish(failed, true)})
	pass := m.Start()
	known["retained"], known["watcher-created"] = m.Observe(), m.Observe()
	chk(kv{"membership-watcher-is-current-observation", m.Seen(known["watcher-created"])}, kv{"membership-complete-pass-finishes", m.Finish(pass, true)})
	var removed []string
	for name, obs := range known {
		if pass.Missing(obs) {
			removed = append(removed, name)
		}
	}
	newer := m.Start()
	chk(kv{"membership-watcher-created-file-survives-sweep", reflect.DeepEqual(removed, []string{"removed"})}, kv{"membership-old-pass-cannot-delete-newer-input", !pass.Missing(known["removed"]) && !m.Finish(pass, true)}, kv{"membership-foreign-pass-rejected", !m.Finish(other.Start(), true) && !other.Seen(known["retained"])}, kv{"membership-replacement-pass-can-finish", m.Finish(newer, true)})
}
func queueCoordinationCases() {
	type in struct {
		s source.Snapshot
		t index.Ticket
	}
	docs, idx := consumerDocuments("coordinator-documents", workspace.DocumentLimits{Entries: 8, FileBytes: 1024, OpenBytes: 8192}), consumerIndex("coordinator-index", index.Limits{Files: 8, Symbols: 16, References: 16, Bytes: 8192})
	q, latest, uri := rec(workspace.NewQueue(4))("coordinator-queue-created"), map[source.URI]*in{}, source.URI("file:///active.yaml")
	accept := func(s source.Snapshot, err error) (*in, error) {
		if err != nil {
			return nil, err
		}
		t, err := idx.Begin(s.URI(), "scope", s.Revision())
		if err != nil {
			return nil, err
		}
		latest[s.URI()] = &in{s, t}
		return latest[s.URI()], q.Put(j(s.URI(), workspace.Current))
	}
	chg := func(text string) (*in, error) {
		prev, _ := docs.Snapshot(uri)
		return accept(docs.Change(uri, prev.Revision(), []source.Change{{Range: source.Span{End: len(prev.Text())}, Text: text}}))
	}
	take := func() (*in, bool) {
		for job, ok := q.Pop(); ok; job, ok = q.Pop() {
			if x, ok := latest[job.URI]; ok {
				return x, true
			}
		}
		return nil, false
	}
	complete := func(x *in) error {
		t := x.s.Text()
		_, err := idx.Commit(x.t, index.Facts{Symbols: []index.Symbol{{ID: "resource", Key: "key", Name: t, Span: source.Span{End: len(t)}, Selection: source.Span{End: len(t)}}}})
		if err == nil && latest[x.s.URI()] == x {
			delete(latest, x.s.URI())
		}
		return err
	}
	fresh := func(name string) bool {
		f, ok, _ := idx.GetFile(uri)
		return ok && f.Fresh && len(f.Facts.Symbols) == 1 && f.Facts.Symbols[0].Name == name
	}
	notify := func(x *in) error { return q.Put(j(x.s.URI(), workspace.Current)) }
	first, e1 := accept(docs.Open(uri, "first"))
	_, e2 := chg("second")
	last, e3 := chg("third")
	check("coordinator-pending-changes-coalesce", e1 == nil && e2 == nil && e3 == nil && q.Len() == 1)
	taken, ok := take()
	chk(kv{"coordinator-pending-pop-uses-latest-input", ok && taken == last && taken.s.Text() == "third"}, kv{"coordinator-pending-latest-committed", complete(taken) == nil && fresh("third")}, kv{"coordinator-pending-obsolete-ticket-rejected", errors.Is(complete(first), index.ErrStaleTicket)}, kv{"coordinator-committed-input-released", len(latest) == 0})
	running, err := chg("running-old")
	lease, ok := take()
	_, e2 = chg("running-middle")
	curIn, e3 := chg("running-new")
	chk(kv{"coordinator-running-input-taken", err == nil && ok && lease == running}, kv{"coordinator-old-notice-while-pending-safe", notify(lease) == nil})
	now, ok := take()
	chk(kv{"coordinator-running-changes-use-latest-input", e2 == nil && e3 == nil && ok && now == curIn}, kv{"coordinator-late-worker-cannot-overwrite", complete(now) == nil && errors.Is(complete(lease), index.ErrStaleTicket) && fresh("running-new")}, kv{"coordinator-old-notice-after-commit-safe", notify(lease) == nil}, kv{"coordinator-completed-input-not-recreated", !snd(take()) && len(latest) == 0 && fresh("running-new")})
	deleting, err := chg("will-delete")
	check("coordinator-deletion-had-running-work", err == nil && snd(take()))
	docs.Close(uri)
	_, rmErr := idx.Remove(uri)
	delete(latest, uri)
	q.Remove(uri)
	chk(kv{"coordinator-deleted-worker-cannot-commit", rmErr == nil && errors.Is(complete(deleting), index.ErrStaleTicket)}, kv{"coordinator-old-notice-after-delete-safe", notify(deleting) == nil})
	_, exists, _ := idx.GetFile(uri)
	check("coordinator-deleted-uri-cannot-resurrect", !snd(take()) && !exists && len(latest) == 0)
	reopened, err := accept(docs.Open(uri, "reopened-new"))
	check("coordinator-old-notice-after-reopen-safe", err == nil && notify(deleting) == nil)
	reIn, ok := take()
	chk(kv{"coordinator-reopen-uses-new-lifetime", err == nil && ok && reIn == reopened && reIn.s.Revision() > deleting.s.Revision()}, kv{"coordinator-reopen-rejects-old-fact-ticket", complete(reIn) == nil && errors.Is(complete(deleting), index.ErrStaleTicket) && fresh("reopened-new")})
	bnd := rec(workspace.NewQueue(1))("coordinator-bounded-queue-created")
	chk(kv{"coordinator-coalescing-at-capacity", bnd.Put(j("file:///a", workspace.Background)) == nil && bnd.Put(j("file:///a", workspace.Current)) == nil && bnd.Len() == 1}, kv{"coordinator-explicit-backpressure", errors.Is(bnd.Put(j("file:///b", workspace.Background)), workspace.ErrLimit)})
	sel, ok := bnd.Pop()
	check("coordinator-priority-promotion-preserved", ok && sel.URI == "file:///a" && sel.Priority == workspace.Current)
	fair, valid, counts := rec(workspace.NewQueue(3))("coordinator-fair-queue-created"), true, map[source.URI]int{}
	for _, job := range []workspace.Job{j("current", workspace.Current), j("related", workspace.Related), j("background", workspace.Background)} {
		valid = fair.Put(job) == nil && valid
	}
	for range 13 {
		job, ok := fair.Pop()
		counts[job.URI]++
		valid = valid && ok && fair.Put(job) == nil
	}
	check("coordinator-same-fair-service", valid && counts["current"] == 8 && counts["related"] == 4 && counts["background"] == 1)
}
func scannerCases() {
	root, bg := fixtureDirectory("scanner"), context.Background()
	defer os.RemoveAll(root)
	for name, text := range map[string]string{"a.yaml": "name: a\n", "repo/one.yml": "name: one\n", "repo/two.yaml": "name: two\n", "readme.txt": "ordinary", "repo/binary.bin": "ordinary", "vendor/hidden.yaml": "ignored: true\n", ".git/hidden.yaml": "ignored: true\n"} {
		check("scanner-fixture-"+name, writeFixture(root, name, text) == nil)
	}
	s := rec(yamlScanner(root, 32))("scanner-created-without-traversal")
	defer s.Close()
	b, err := s.Next(canceledCtx(), 1)
	chk(kv{"scanner-late-fixture", writeFixture(root, "late.yaml", "name: late\n") == nil}, kv{"scanner-zero-work-rejected", snd(s.Next(bg, 0)) != nil}, kv{"scanner-excess-work-rejected", snd(s.Next(bg, 4097)) != nil}, kv{"scanner-cancel-not-complete", errors.Is(err, context.Canceled) && !b.Done && !b.Complete})
	obs, want := drainScanner(s, 1), []string{filepath.Join(root, "a.yaml"), filepath.Join(root, "late.yaml"), filepath.Join(root, "repo", "one.yml"), filepath.Join(root, "repo", "two.yaml")}
	sort.Strings(want)
	sort.Strings(obs.files)
	chk(kv{"scanner-resumes-to-complete", obs.err == nil && obs.done && obs.complete && obs.issues == 0}, kv{"scanner-candidates-exact-once", reflect.DeepEqual(obs.files, want)}, kv{"scanner-bounded-work", obs.maxBatch <= 1 && obs.visited > len(want)})
	workspaceEvidence["smallScan"] = map[string]any{"visited": obs.visited, "files": len(obs.files), "maxBatchVisited": obs.maxBatch}
	gen := rec(workspace.NewScanner([]string{root}, workspace.ScanOptions{MaxDirectories: 32}))("generic-scanner-created")
	defer gen.Close()
	gObs := drainScanner(gen, 8)
	chk(kv{"scanner-no-hidden-yaml-or-directory-policy", gObs.err == nil && gObs.complete && len(gObs.files) == 8}, kv{"scanner-invalid-extension-rejected", snd(workspace.NewScanner([]string{root}, workspace.ScanOptions{Extensions: []string{"yaml"}, MaxDirectories: 32})) != nil}, kv{"scanner-invalid-exclude-rejected", snd(workspace.NewScanner([]string{root}, workspace.ScanOptions{ExcludeDirs: []string{"../escape"}, MaxDirectories: 32})) != nil}, kv{"scanner-invalid-directory-limit-rejected", snd(workspace.NewScanner([]string{root}, workspace.ScanOptions{})) != nil}, kv{"scanner-empty-root-rejected", snd(workspace.NewScanner([]string{""}, workspace.ScanOptions{MaxDirectories: 1})) != nil})
	linkFile, linkDir := filepath.Join(root, "linked.yaml"), filepath.Join(root, "linked-dir")
	if fErr, dErr := os.Symlink(filepath.Join(root, "a.yaml"), linkFile), os.Symlink(filepath.Join(root, "repo"), linkDir); fErr != nil || dErr != nil {
		workspaceEvidence["symlinkCoverage"] = map[string]any{"status": "unavailable", "fileError": fmt.Sprint(fErr), "directoryError": fmt.Sprint(dErr)}
		check("symlink-fixture-or-windows-restriction", runtime.GOOS == "windows")
		return
	}
	ss := rec(yamlScanner(root, 32))("symlink-scanner-created")
	defer ss.Close()
	so, linked := drainScanner(ss, 8), false
	for _, f := range so.files {
		linked = linked || f == linkFile || strings.HasPrefix(f, linkDir+string(filepath.Separator))
	}
	workspaceEvidence["symlinkCoverage"] = map[string]any{"status": "executed", "candidates": len(so.files)}
	lr := rec(yamlScanner(linkDir, 32))("symlink-root-created-without-io")
	defer lr.Close()
	lo := drainScanner(lr, 8)
	chk(kv{"symlinks-not-candidates-or-traversed", so.err == nil && so.done && so.complete && !linked && len(so.files) == 4}, kv{"symlink-root-explicitly-incomplete", lo.err == nil && lo.done && !lo.complete && lo.issues > 0 && len(lo.files) == 0})
}
func scannerFailureCases() {
	root := fixtureDirectory("scanner-failures")
	defer os.RemoveAll(root)
	check("limited-root-fixture", writeFixture(root, "included.yaml", "name: included\n") == nil)
	for n := range 4 {
		check(fmt.Sprintf("limited-subdir-%d", n), writeFixture(root, fmt.Sprintf("dir-%d/file.yaml", n), "name: hidden\n") == nil)
	}
	s, missing, ord := rec(yamlScanner(root, 1))("limited-scanner-created"), rec(yamlScanner(filepath.Join(root, "does-not-exist"), 8))("missing-root-constructor-does-not-read"), rec(yamlScanner(root, 16))("priority-boundary-scanner-created")
	defer missing.Close()
	defer ord.Close()
	obs, mObs := drainScanner(s, 4), drainScanner(missing, 2)
	chk(kv{"directory-limit-not-false-complete", obs.err == nil && obs.done && !obs.complete && obs.issues > 0}, kv{"directory-limit-keeps-independent-files", reflect.DeepEqual(obs.files, []string{filepath.Join(root, "included.yaml")})}, kv{"limited-scanner-closed", s.Close() == nil}, kv{"missing-root-not-false-complete", mObs.err == nil && mObs.done && !mObs.complete && mObs.issues > 0}, kv{"priority-cannot-escape-root", ord.Prioritize(filepath.Dir(root)) != nil}, kv{"priority-cannot-bypass-exclude", ord.Prioritize(filepath.Join(root, "vendor")) != nil}, kv{"scanner-explicit-close", ord.Close() == nil})
	b, err := ord.Next(context.Background(), 1)
	check("closed-scanner-not-complete", err != nil && !b.Complete)
}
func scannerInteractionCases() {
	root, bg := fixtureDirectory("scanner-interaction"), context.Background()
	defer os.RemoveAll(root)
	okFix := makeNoise(root, "bulk/%04d.yaml", "name: background\n", 800) && makeNoise(root, "bulk/%04d.txt", "ordinary", 800)
	if check("large-fixture-created", okFix); !okFix {
		return
	}
	s := rec(yamlScanner(root, 16))("interaction-scanner-created")
	defer s.Close()
	var prefixFiles []string
	prefixVisited, prefixMaxBatch := 0, 0
	for n := 0; n < 32 && (prefixVisited < 512 || len(prefixFiles) == 0); n++ {
		b, err := s.Next(bg, 64)
		if err != nil || b.Done {
			check("background-scan-started", false)
			return
		}
		prefixFiles, prefixVisited, prefixMaxBatch = append(prefixFiles, b.Files...), prefixVisited+b.Visited, max(prefixMaxBatch, b.Visited)
	}
	inBulk := true
	for _, f := range prefixFiles {
		inBulk = inBulk && strings.HasPrefix(f, filepath.Join(root, "bulk")+string(filepath.Separator))
	}
	intr, cErr := s.Next(canceledCtx(), 2)
	chk(kv{"background-scan-started", prefixVisited >= 512 && len(prefixFiles) > 0 && inBulk}, kv{"priority-fixture-created", writeFixture(root, "active/current.yaml", "name: disk\n") == nil}, kv{"started-scan-cancel-not-complete", errors.Is(cErr, context.Canceled) && !intr.Done && !intr.Complete}, kv{"current-directory-prioritized", s.Prioritize(filepath.Join(root, "active")) == nil})
	first, err := s.Next(bg, 2)
	activePath := filepath.Join(root, "active", "current.yaml")
	check("current-directory-served-before-bulk", err == nil && reflect.DeepEqual(first.Files, []string{activePath}) && !first.Done)
	q, d, curURI, reads := rec(workspace.NewQueue(8))("interaction-queue-created"), consumerDocuments("interaction-documents", workspace.DocumentLimits{Entries: 4, FileBytes: 4096, OpenBytes: 8192}), source.URI("file:current-document"), 0
	rec(d.Open(curURI, "name: unsaved\n"))("interaction-overlay-created")
	chk(kv{"interaction-background-queued", q.Put(j("file:background", workspace.Background)) == nil}, kv{"interaction-current-queued", q.Put(j(curURI, workspace.Current)) == nil})
	job, found := q.Pop()
	t1, e1 := readForConsumer(bg, d, curURI, filepath.Join(root, "not-present.yaml"), 4096, &reads)
	chk(kv{"current-document-runs-during-discovery", found && job.URI == curURI && e1 == nil && t1.Text() == "name: unsaved\n" && reads == 0}, kv{"interaction-overlay-closed", d.Close(curURI)})
	t2, e2 := readForConsumer(bg, d, curURI, activePath, 4096, &reads)
	chk(kv{"close-forces-new-disk-read", e2 == nil && t2.Text() == "name: disk\n" && reads == 1}, kv{"interaction-disk-edited", writeFixture(root, "active/current.yaml", "name: new-disk\n") == nil})
	t3, e3 := readForConsumer(bg, d, curURI, activePath, 4096, &reads)
	rem := drainScanner(s, 8)
	allFiles, seen, onlyCand := append(append(prefixFiles, first.Files...), rem.files...), map[string]bool{}, true
	for _, f := range allFiles {
		onlyCand, seen[f] = onlyCand && filepath.Ext(f) == ".yaml" && !seen[f], true
	}
	totalVisited := prefixVisited + first.Visited + rem.visited
	chk(kv{"consumer-cannot-reuse-old-disk-text", e3 == nil && t3.Text() == "name: new-disk\n" && reads == 2}, kv{"large-scan-progress-preserved", rem.err == nil && rem.done && rem.complete && len(allFiles) == 801 && onlyCand}, kv{"ordinary-files-never-become-parse-jobs", totalVisited >= 1600 && len(allFiles) == 801}, kv{"large-scan-work-stays-bounded", prefixMaxBatch <= 64 && first.Visited <= 2 && rem.maxBatch <= 8}, kv{"large-scan-does-not-restart-processed-prefix", totalVisited <= 1800})
	workspaceEvidence["largeScan"] = map[string]any{"candidates": len(allFiles), "ordinaryFiles": 800, "visited": totalVisited, "maxVisited": 1800, "prefixVisited": prefixVisited, "maxBatchVisited": rem.maxBatch, "diskReads": reads}
}
func scannerLifecycleCases() {
	root, bg := fixtureDirectory("scanner-lifecycle"), context.Background()
	defer os.RemoveAll(root)
	valid := makeNoise(root, "noise-%04d.txt", "noise", 1200) && writeFixture(root, "current/target.yaml", "kind: Resource\n") == nil
	related, target := filepath.Join(root, "current"), filepath.Join(root, "current", "target.yaml")
	want := []string{target}
	for n := range 3 {
		p := fmt.Sprintf("background-%d/value.yaml", n)
		valid, want = writeFixture(root, p, "kind: Resource\n") == nil && valid, append(want, filepath.Join(root, filepath.FromSlash(p)))
	}
	check("scanner-lifecycle-fixtures", valid)
	s := rec(workspace.NewScanner([]string{root, related}, workspace.ScanOptions{Extensions: []string{".yaml"}, MaxDirectories: 32}))("scanner-lifecycle-created")
	defer s.Close()
	initB, e1 := s.Next(bg, 1)
	pErr := s.Prioritize(related)
	urg, e2 := s.Next(bg, 4)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	part, e3 := s.Next(&cancelAfterChecks{ctx, cancel, 11}, 100)
	rem := drainScanner(s, 31)
	files := append(append(append(initB.Files, urg.Files...), part.Files...), rem.files...)
	sort.Strings(files)
	sort.Strings(want)
	wErr, pErr2 := writeFixture(root, "after-completion.yaml", "late: yes\n"), s.Prioritize(root)
	again, e4 := s.Next(bg, 10)
	chk(kv{"scanner-background-cursor-started-within-budget", e1 == nil && initB.Visited == 1 && !initB.Done}, kv{"scanner-related-directory-within-four-units", pErr == nil && e2 == nil && len(urg.Files) == 1 && urg.Files[0] == target}, kv{"scanner-mid-scan-cancellation-explicit", errors.Is(e3, context.Canceled) && part.Visited > 0 && !part.Complete}, kv{"scanner-overlapping-roots-resume-exactly", rem.err == nil && rem.done && rem.complete && rem.issues == 0 && len(initB.Issues)+len(urg.Issues)+len(part.Issues) == 0 && reflect.DeepEqual(files, want)}, kv{"scanner-non-yaml-work-remains-bounded", rem.maxBatch <= 31}, kv{"scanner-completed-directory-not-requeued", wErr == nil && pErr2 == nil && e4 == nil && again.Done && again.Complete && len(again.Files) == 0})
	missing := filepath.Join(root, "initially-missing")
	failed := rec(workspace.NewScanner([]string{missing}, workspace.ScanOptions{MaxDirectories: 4}))("scanner-lifecycle-missing-created")
	defer failed.Close()
	bad, e1 := failed.Next(bg, 10)
	wErr, pErr = writeFixture(missing, "new.yaml", "late: yes\n"), failed.Prioritize(missing)
	rep, e2 := failed.Next(bg, 10)
	chk(kv{"scanner-failed-directory-explicitly-incomplete", e1 == nil && bad.Done && !bad.Complete && len(bad.Issues) == 1}, kv{"scanner-failed-directory-not-requeued-in-pass", wErr == nil && pErr == nil && e2 == nil && rep.Done && !rep.Complete && len(rep.Files) == 0})
}
func scannerPromotionCases() {
	root, bg := fixtureDirectory("scanner-promotions"), context.Background()
	defer os.RemoveAll(root)
	a, b, c := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c")
	check("scanner-promotion-fixtures", os.MkdirAll(b, 0700) == nil && makeNoise(root, "a/noise-%04d.txt", "noise", 1000) && writeFixture(root, "c/target.yaml", "kind: Resource\n") == nil)
	target := filepath.Join(c, "target.yaml")
	for _, tc := range []struct {
		state  string
		paused bool
		roots  []string
	}{{"active", false, []string{a, c}}, {"paused", true, []string{a, b, c}}} {
		s, err := workspace.NewScanner(tc.roots, workspace.ScanOptions{Extensions: []string{".yaml"}, MaxDirectories: 8})
		ok := err == nil && snd(s.Next(bg, 1)) == nil && (!tc.paused || (s.Prioritize(b) == nil && snd(s.Next(bg, 1)) == nil)) && s.Prioritize(a) == nil && (!tc.paused || snd(s.Next(bg, 2)) == nil) && s.Prioritize(c) == nil
		batch, err := s.Next(bg, 4)
		rem := drainScanner(s, 31)
		chk(kv{"scanner-" + tc.state + "-directory-promotion-retained", ok && err == nil && len(batch.Files) == 0 && batch.Visited == 4}, kv{"scanner-" + tc.state + "-promotion-still-discovers-exactly", ok && rem.complete && rem.err == nil && rem.issues == 0 && len(rem.files) == 1 && rem.files[0] == target && s.Close() == nil})
	}
}
