// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bytes"
	"fmt"
	"io"
)

// FramingStage identifies the part of the archive being read.
type FramingStage string

const (
	RecordBoundary   FramingStage = "record boundary"
	WARCSignature    FramingStage = "WARC signature"
	GzipSignature    FramingStage = "gzip signature"
	GzipHeader       FramingStage = "gzip header"
	RecordVersion    FramingStage = "WARC version"
	RecordHeader     FramingStage = "WARC header"
	RecordBlock      FramingStage = "WARC block"
	RecordTerminator FramingStage = "end of record marker"
	GzipTrailer      FramingStage = "gzip trailer"
)

// RecordFramingError identifies a framing failure. Use errors.Is and errors.As
// to inspect the underlying read, syntax or length error.
type RecordFramingError struct {
	Stage  FramingStage
	Detail string
	Err    error
	ended  bool // Observed EOF, as distinct from an underlying read failure.
}

func (e *RecordFramingError) Error() string {
	if e.Detail != "" {
		return e.Detail + ": " + e.Err.Error()
	}
	return "reading " + string(e.Stage) + ": " + e.Err.Error()
}

func (e *RecordFramingError) Unwrap() error { return e.Err }

func framingError(stage FramingStage, detail string, err error) *RecordFramingError {
	ended := err == io.EOF
	if ended {
		err = io.ErrUnexpectedEOF
	}
	return &RecordFramingError{Stage: stage, Detail: detail, Err: err, ended: ended}
}

func markerError(buf []byte, err error) error {
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return framingError(RecordTerminator, "", err)
	}
	msg := "incomplete end of record marker"
	switch {
	case len(buf) == 0:
		msg = "missing end of record marker"
	case bytes.Equal(buf, []byte("\n")) || bytes.Equal(buf, []byte("\n\n")):
		msg = "missing carriage return in end of record marker"
	}
	return framingError(RecordTerminator, fmt.Sprintf("%s: expected %q, got %q", msg, crlfcrlf, buf), err)
}

func blockReadError(length, n int64, err error) error {
	if n < length && (err == nil || err == io.EOF || err == io.ErrUnexpectedEOF) {
		mismatch := &ContentLengthError{Expected: length, Actual: n}
		failure := framingError(RecordBlock, "", fmt.Errorf("%w: %w", mismatch, io.ErrUnexpectedEOF))
		failure.ended = err == nil || err == io.EOF
		return failure
	}
	if err != nil {
		return framingError(RecordBlock, "", err)
	}
	return nil
}
