// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"
)

// WriterPool distributes requests round-robin among independent FileWriters.
// Calls run on the submitting goroutine. Hooks may run concurrently.
type WriterPool struct {
	barrier  sync.RWMutex
	writers  []*FileWriter
	next     atomic.Uint64
	closed   bool
	closeErr error
}

type lockedGenerator struct {
	mu        sync.Mutex
	generator WarcFileNameGenerator
}

func (g *lockedGenerator) NewWarcfileName() (string, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.generator.NewWarcfileName()
}

// NewWriterPool creates count writers sharing a synchronized filename generator.
func NewWriterPool(count int, opts ...FileWriterOption) (*WriterPool, error) {
	if count <= 0 {
		return nil, errors.New("gowarc: writer count must be positive")
	}
	o, err := fileOptions(opts)
	if err != nil {
		return nil, err
	}
	o.nameGenerator = &lockedGenerator{generator: o.nameGenerator}
	p := &WriterPool{writers: make([]*FileWriter, count)}
	for i := range p.writers {
		p.writers[i] = &FileWriter{opts: o}
	}
	return p, nil
}

func (p *WriterPool) pick() *FileWriter {
	return p.writers[(p.next.Add(1)-1)%uint64(len(p.writers))]
}

// Write borrows a record until the call returns.
func (p *WriterPool) Write(r WarcRecord) (WriteResult, error) {
	p.barrier.RLock()
	defer p.barrier.RUnlock()
	if p.closed {
		return WriteResult{}, os.ErrClosed
	}
	return p.pick().Write(r)
}

// WriteBatch sends the whole batch to a single FileWriter.
func (p *WriterPool) WriteBatch(records ...WarcRecord) ([]WriteResult, error) {
	p.barrier.RLock()
	defer p.barrier.RUnlock()
	if p.closed {
		return nil, os.ErrClosed
	}
	return p.pick().WriteBatch(records...)
}

// Rotate waits for admitted writes before rotating every file.
func (p *WriterPool) Rotate() error {
	p.barrier.Lock()
	defer p.barrier.Unlock()
	if p.closed {
		return os.ErrClosed
	}
	var err error
	for _, w := range p.writers {
		err = errors.Join(err, w.Rotate())
	}
	return err
}

// Close waits for admitted writes and collects all finalization errors.
func (p *WriterPool) Close() error {
	p.barrier.Lock()
	defer p.barrier.Unlock()
	if !p.closed {
		p.closed = true
		for _, w := range p.writers {
			p.closeErr = errors.Join(p.closeErr, w.Close())
		}
	}
	return p.closeErr
}
