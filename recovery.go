// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/nationallibraryofnorway/gowarc/v7/internal/diskbuffer"
)

// IncompleteRecordError reports a record cut short by EOF in the input
// stream or within a gzip member. It wraps a [RecordFramingError] and
// matches [io.ErrUnexpectedEOF]. This error is independent of whether
// [WithPartialRecords] was requested.
type IncompleteRecordError struct {
	Stage FramingStage
	// Expected and Actual count uncompressed block bytes. Both are -1
	// when the WARC header was incomplete.
	Expected int64
	Actual   int64
	// Final is true only when physical EOF was confirmed. A short WARC
	// inside a complete gzip member can have another member after it.
	Final bool
	Err   error
}

func (e *IncompleteRecordError) Error() string { return e.Err.Error() }
func (e *IncompleteRecordError) Unwrap() error { return e.Err }

func (o *warcRecordOptions) readerError() error {
	if o.headerOnly && o.rawBlockFallback {
		return errors.New("gowarc: WithRawBlockFallback requires a full record read")
	}
	if o.headerOnly && o.partialRecords {
		return errors.New("gowarc: WithPartialRecords requires a full record read")
	}
	return nil
}

// gzipSource preserves ReadByte for exact member boundaries and distinguishes
// physical EOF from truncated input reported by the underlying storage.
type gzipSource struct {
	r   *bufio.Reader
	err error
}

func (s *gzipSource) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

func (s *gzipSource) ReadByte() (byte, error) {
	c, err := s.r.ReadByte()
	if err != nil {
		s.err = err
	}
	return c, err
}

type recordFrame struct {
	record         *warcRecord
	gzip           *gzipSource
	raw            diskbuffer.Buffer
	marker         []byte
	originalHeader *WarcFields
}

// Read the declared block before interpreting its contents. EOF inside an
// embedded protocol must never be treated as the end of the archive.
func (f *recordFrame) storeBlock(r io.Reader) error {
	wr := f.record
	if wr.headers.hasDuplicate(ContentLength) {
		return duplicateField(ContentLength)
	}
	length, err := parseHeaderDecimal(wr.headers.Get(ContentLength))
	if err != nil {
		return invalidHeader(ContentLength, err)
	}
	f.raw = diskbuffer.New(wr.opts.bufferOptions...)
	wr.closer = f.raw.Close
	n, err := f.raw.ReadFrom(io.LimitReader(r, length))
	return blockReadError(length, n, err)
}

func (f *recordFrame) parseStoredBlock() ([]error, error) {
	wr := f.record
	findings, err := wr.parseBlock(f.raw)
	if err != nil {
		return findings, err
	}
	digests, err := wr.ValidateDigest()
	return append(findings, digests...), err
}

// classifyIncomplete runs before parsing buffered content. A protocol EOF,
// a storage error or a failed gzip checksum is not proof of truncation.
func (f *recordFrame) classifyIncomplete(b *bufio.Reader, err error) error {
	cause, ok := err.(*RecordFramingError)
	if !ok || !errors.Is(cause, io.ErrUnexpectedEOF) || len(bytes.Trim(f.marker, "\r\n")) != 0 {
		return err
	}
	final := true
	if f.gzip == nil {
		if !cause.ended {
			return err
		}
		// Failed Peek leaves the partial signature or delimiter buffered.
		// Account for it in the physical record size.
		_, _ = b.Discard(b.Buffered())
	} else {
		switch f.gzip.err {
		case io.EOF: // Physical EOF while decoding the member.
		case nil:
			if !cause.ended {
				return err
			}
			// The gzip member ended cleanly. Leave any following input intact.
			_, next := b.Peek(1)
			if next != nil && next != io.EOF {
				return errors.Join(err, next)
			}
			final = next == io.EOF
		default:
			return err
		}
	}
	incomplete := &IncompleteRecordError{Stage: cause.Stage, Expected: -1, Actual: -1, Final: final, Err: cause}
	if f.record != nil {
		h := f.record.headers
		length, parseErr := parseHeaderDecimal(h.Get(ContentLength))
		if parseErr != nil || h.hasDuplicate(ContentLength) {
			return err
		}
		incomplete.Expected, incomplete.Actual = length, length
		var mismatch *ContentLengthError
		if errors.As(cause, &mismatch) {
			incomplete.Expected, incomplete.Actual = mismatch.Expected, mismatch.Actual
		}
	}
	return incomplete
}

// The stored digest labels describe the original capture. Do not use them
// to interpret the bytes that happened to survive.
func (f *recordFrame) partialRecord(incomplete *IncompleteRecordError) (WarcRecord, error) {
	wr := f.record
	d, err := newDigest(wr.opts.defaultDigestAlgorithm, wr.opts.defaultDigestEncoding)
	if err != nil {
		return nil, errors.Join(incomplete, err, f.raw.Close())
	}
	wr.headers = f.originalHeader
	wr.block = newGenericBlock(wr.opts, f.raw, d)
	wr.incomplete = incomplete
	return wr, incomplete
}

// RawBlockFallbackError reports failure to interpret a complete content block.
// The record retains the original bytes and has no verified payload digest.
type RawBlockFallbackError struct {
	Content EmbeddedContentKind
	Kind    BlockFailureKind
	Err     error
}

func (e *RawBlockFallbackError) Error() string { return "retained raw block: " + e.Err.Error() }
func (e *RawBlockFallbackError) Unwrap() error { return e.Err }

// useRawBlock discards partial parser state and hashes the original bytes.
// Read explicitly so that a temporary file failure cannot become a digest.
func (wr *warcRecord) useRawBlock(stored diskbuffer.Buffer) error {
	if _, err := stored.Seek(0, io.SeekStart); err != nil {
		return err
	}
	d, err := newDigestFromField(wr, WarcBlockDigest)
	if err != nil {
		return err
	}
	block := newGenericBlock(wr.opts, stored, d)
	raw, err := block.RawBytes()
	if err != nil {
		return err
	}
	if _, err = io.Copy(io.Discard, raw); err != nil {
		return err
	}
	wr.block = block
	return nil
}
