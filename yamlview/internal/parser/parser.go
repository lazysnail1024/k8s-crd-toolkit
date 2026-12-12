//go:build cgo && !purego

package parser

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"

	yaml "github.com/lazysnail1024/k8s-crd-toolkit/yamlview/internal/parser/grammar"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

const (
	defaultMaxWorkers  = 2
	defaultIdleTimeout = 5 * time.Second
)

type (
	parseCall struct {
		ctx    context.Context
		text   string
		data   []byte
		parser *sitter.Parser
	}
	parseJob struct {
		call   *parseCall
		result chan parseResult
	}
	parseResult struct {
		tree *sitter.Tree
		err  error
	}
	workerPool struct {
		maxWorkers int
		idleExpiry time.Duration
		jobs       chan parseJob
		done       chan struct{}

		mu      sync.Mutex
		active  int
		waiters int
		closed  bool
		wg      sync.WaitGroup
	}
)

var (
	initLangOnce sync.Once
	yamlLanguage *sitter.Language
	kindNames    []string
	fieldNames   []string

	defaultOnce sync.Once
	defaultPool *workerPool
)

func initLanguage() {
	initLangOnce.Do(func() {
		useNativeAllocator()
		yamlLanguage = sitter.NewLanguage(yaml.Language())
		kindNames = make([]string, yamlLanguage.NodeKindCount())
		for id := range kindNames {
			kindNames[id] = yamlLanguage.NodeKindForId(uint16(id))
		}
		fieldNames = make([]string, yamlLanguage.FieldCount()+1)
		for id := 1; id < len(fieldNames); id++ {
			fieldNames[id] = yamlLanguage.FieldNameForId(uint16(id))
		}
	})
}

// Default returns the process-wide Tree-sitter fallback backend. Workers are
// started lazily on demand and reclaimed after idle expiry.
func Default() Backend {
	defaultOnce.Do(func() {
		defaultPool = newWorkerPool(defaultMaxWorkers, defaultIdleTimeout)
	})
	return defaultPool
}

// New creates an isolated Tree-sitter fallback backend with explicit Close.
func New(maxWorkers int, idleExpiry time.Duration) Backend {
	return newWorkerPool(maxWorkers, idleExpiry)
}

func newWorkerPool(maxWorkers int, idleExpiry time.Duration) *workerPool {
	if maxWorkers <= 0 {
		maxWorkers = defaultMaxWorkers
	}
	if idleExpiry <= 0 {
		idleExpiry = defaultIdleTimeout
	}
	return &workerPool{
		maxWorkers: maxWorkers,
		idleExpiry: idleExpiry,
		jobs:       make(chan parseJob),
		done:       make(chan struct{}),
	}
}

func (p *workerPool) activeWorkers() int {
	p.mu.Lock()
	n := p.active
	p.mu.Unlock()
	return n
}

func (p *workerPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.done)
	p.mu.Unlock()
	p.wg.Wait()
	return nil
}

func (p *workerPool) submit(ctx context.Context, job parseJob) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	select {
	case p.jobs <- job:
		p.mu.Unlock()
		return nil
	default:
	}
	p.waiters++
	if p.active < p.maxWorkers {
		p.active++
		p.wg.Add(1)
		go p.runWorker()
	}
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.waiters--
		p.mu.Unlock()
	}()

	select {
	case p.jobs <- job:
		return nil
	case <-p.done:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *workerPool) runWorker() {
	defer p.wg.Done()
	runtime.LockOSThread()
	var reused *sitter.Parser
	defer func() {
		if reused != nil {
			reused.Close()
		}
	}()
	timer := time.NewTimer(p.idleExpiry)
	defer timer.Stop()

	for {
		select {
		case <-p.done:
			p.mu.Lock()
			p.active--
			p.mu.Unlock()
			return
		default:
		}
		select {
		case job := <-p.jobs:
			timer.Stop()
			select {
			case <-p.done:
				job.call.closeParser()
				job.result <- parseResult{nil, ErrClosed}
				p.mu.Lock()
				p.active--
				p.mu.Unlock()
				return
			default:
			}
			tree, err := job.call.slice(&reused)
			job.result <- parseResult{tree, err}
			job = parseJob{}
			timer.Reset(p.idleExpiry)
		case <-p.done:
			p.mu.Lock()
			p.active--
			p.mu.Unlock()
			return
		case <-timer.C:
			p.mu.Lock()
			if p.waiters > 0 {
				p.mu.Unlock()
				timer.Reset(p.idleExpiry)
				continue
			}
			p.active--
			p.mu.Unlock()
			return
		}
	}
}

func (p *workerPool) Parse(ctx context.Context, text string) (Node, error) {
	if err := ctx.Err(); err != nil {
		return Node{}, err
	}
	initLanguage()
	job := parseJob{&parseCall{ctx: ctx, text: text}, make(chan parseResult, 1)}
	if err := p.submit(ctx, job); err != nil {
		return Node{}, err
	}
	for {
		value := <-job.result
		if value.err != nil {
			return Node{}, value.err
		}
		if value.tree != nil {
			defer value.tree.Close()
			cursor := value.tree.Walk()
			defer cursor.Close()
			return copyCursor(ctx, cursor, 0, true)
		}
		if err := p.submit(ctx, job); err != nil {
			job.call.closeParser()
			return Node{}, err
		}
	}
}
func (call *parseCall) closeParser() {
	if call.parser != nil {
		call.parser.Close()
		call.parser = nil
	}
	call.data, call.text = nil, ""
}
func (call *parseCall) slice(reused **sitter.Parser) (*sitter.Tree, error) {
	if err := call.ctx.Err(); err != nil {
		call.closeParser()
		return nil, err
	}
	yaml.Begin()
	if call.parser == nil {
		if *reused != nil {
			call.parser, *reused = *reused, nil
		} else {
			call.parser = sitter.NewParser()
			if err := call.parser.SetLanguage(yamlLanguage); err != nil {
				call.closeParser()
				return nil, err
			}
			call.parser.SetTimeoutMicros(10000)
		}
		call.data, call.text = []byte(call.text), ""
	}
	tree := call.parser.Parse(call.data, nil)
	err := call.ctx.Err()
	if err == nil && yaml.Exceeded() {
		err = fmt.Errorf("yamlview: scanner state budget exceeded")
	}
	if err != nil {
		if tree != nil {
			tree.Close()
		}
		call.closeParser()
		return nil, err
	}
	if tree != nil {
		if *reused == nil {
			*reused, call.parser = call.parser, nil
		}
		call.closeParser()
	}
	return tree, nil
}
func nodeKind(n *sitter.Node) string {
	if id := n.KindId(); int(id) < len(kindNames) {
		return kindNames[id]
	}
	return n.Kind()
}
func fieldName(id uint16) string {
	if int(id) < len(fieldNames) {
		return fieldNames[id]
	}
	return ""
}
func copyCursor(ctx context.Context, c *sitter.TreeCursor, depth int, checkDamage bool) (Node, error) {
	if e := ctx.Err(); e != nil {
		return Node{}, e
	}
	n := c.Node()
	k := nodeKind(n)
	if k == "block_mapping" || k == "flow_mapping" || k == "block_sequence" || k == "flow_sequence" {
		depth++
	}
	if depth > 256 {
		return Node{}, fmt.Errorf("yamlview: depth exceeds 256")
	}
	damaged, missing := k == "ERROR", false
	if checkDamage {
		hasErr := n.HasError()
		missing, damaged = hasErr && n.IsMissing(), hasErr || damaged
	}
	r := Node{Kind: k, Start: int(n.StartByte()), End: int(n.EndByte()), Damaged: damaged, Missing: missing}
	if !damaged && (k == "plain_scalar" || k == "double_quote_scalar" || k == "single_quote_scalar" || k == "alias") {
		return r, nil
	}
	wantFields := k == "block_mapping_pair" || k == "flow_pair"
	if c.GotoFirstChild() {
		for {
			child := c.Node()
			if child.IsNamed() {
				var field string
				if wantFields {
					field = fieldName(c.FieldId())
				}
				sub, e := copyCursor(ctx, c, depth, damaged)
				if e != nil {
					c.GotoParent()
					return Node{}, e
				}
				r.Children = append(r.Children, sub)
				if wantFields {
					r.Fields = append(r.Fields, field)
				}
			} else if damaged && child.IsMissing() {
				r.Children = append(r.Children, Node{Kind: nodeKind(child), Start: int(child.StartByte()), End: int(child.EndByte()), Damaged: true, Missing: true})
				if wantFields {
					r.Fields = append(r.Fields, "")
				}
			}
			if !c.GotoNextSibling() {
				break
			}
		}
		c.GotoParent()
	}
	return r, nil
}
