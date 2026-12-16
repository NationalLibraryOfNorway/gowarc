// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/klauspost/compress/gzip"
)

// Compression selects the output format of a Writer.
type Compression uint8

const (
	Plain Compression = iota
	Gzip
)

// WriterConfig describes a stream at its current position. Offset labels
// the first byte written. NewWriter never seeks.
type WriterConfig struct {
	Compression Compression
	Level       *int // nil selects the gzip library default
	Offset      int64
}

// WriteResult locates a complete record. FileName is empty for streams.
// Position includes any gzip envelope.
type WriteResult struct {
	FileName string
	Position Position
}

// Writer writes records serially, each in its own member when using gzip.
// It borrows the destination and all records. It is not safe for concurrent use.
type Writer struct {
	out    countedWriter
	gz     *gzip.Writer
	err    error
	closed bool
}

func (c WriterConfig) validate() error {
	if c.Offset < 0 {
		return errors.New("gowarc: negative output offset")
	}
	if c.Compression != Plain && c.Compression != Gzip {
		return errors.New("gowarc: unknown compression")
	}
	if c.Level != nil && (*c.Level < gzip.DefaultCompression || *c.Level > gzip.BestCompression) {
		return fmt.Errorf("gowarc: invalid compression level %d", *c.Level)
	}
	return nil
}

// NewWriter writes to dst without taking ownership of it.
func NewWriter(dst io.Writer, cfg WriterConfig) (*Writer, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if dst == nil {
		return nil, errors.New("gowarc: missing destination")
	}
	w := &Writer{out: countedWriter{dst: dst, offset: cfg.Offset}}
	if cfg.Compression == Gzip {
		level := gzip.DefaultCompression
		if cfg.Level != nil {
			level = *cfg.Level
		}
		gz, err := gzip.NewWriterLevel(nil, level)
		if err != nil {
			return nil, err
		}
		w.gz = gz
	}
	return w, nil
}

// Write writes a single record. After an output failure the stream cannot
// be reused. A record rejected before serialization leaves it usable.
func (w *Writer) Write(r WarcRecord) (WriteResult, error) {
	if w.closed {
		return WriteResult{}, os.ErrClosed
	}
	if w.err != nil {
		return WriteResult{}, w.err
	}
	if err := writable(r); err != nil {
		return WriteResult{}, err
	}
	return w.write(r, r.WarcHeader())
}

// write accepts a private header for file-specific references.
func (w *Writer) write(r WarcRecord, h *WarcFields) (WriteResult, error) {
	start := w.out.offset
	var dst io.Writer = &w.out
	if w.gz != nil {
		w.gz.Reset(dst)
		dst = w.gz
	}
	err := serialize(dst, r, h)
	if w.gz != nil {
		err = errors.Join(err, w.gz.Close())
	}
	if err != nil {
		w.err = err
		return WriteResult{}, err
	}
	return WriteResult{Position: Position{Offset: start, Size: w.out.offset - start, Space: Physical}}, nil
}

// Close releases the compressor and reports any previous output failure.
// The destination remains open.
func (w *Writer) Close() error {
	w.closed = true
	w.gz = nil
	w.out.dst = nil
	return w.err
}

// countedWriter measures bytes accepted by a destination and rejects short
// writes, including those underneath the compressor.
type countedWriter struct {
	dst    io.Writer
	offset int64
}

func (w *countedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > math.MaxInt64-w.offset {
		return 0, errors.New("gowarc: output offset overflow")
	}
	n, err := w.dst.Write(p)
	w.offset += int64(n)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func (w *countedWriter) WriteString(s string) (int, error) {
	if int64(len(s)) > math.MaxInt64-w.offset {
		return 0, errors.New("gowarc: output offset overflow")
	}
	n, err := io.WriteString(w.dst, s)
	w.offset += int64(n)
	if n != len(s) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}
