// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"errors"
	"io"
	"iter"

	"github.com/klauspost/compress/gzip"
)

// SequentialRecord describes a record in the decompressed WARC stream.
// Its offset and size are in uncompressed bytes, including WARC framing.
// They cannot be used to seek in the compressed file.
type SequentialRecord struct {
	WarcRecord         WarcRecord
	UncompressedOffset int64
	UncompressedSize   int64
	Validation         []error
}

// Close releases the record, including any partial block.
func (r SequentialRecord) Close() error {
	if r.WarcRecord != nil {
		return r.WarcRecord.Close()
	}
	return nil
}

// SequentialGzipReader reads a gzip-compressed WARC without requiring
// alignment between records and gzip members.
type SequentialGzipReader struct {
	reader *WarcFileReader
	source io.Closer
}

// NewSequentialGzipReader decompresses all gzip members as one stream.
// Records may share a member or span several. To obtain physical file
// offsets for record-aligned archives, use [NewWarcFileReaderFromStream].
//
// On success the caller must close the reader, which closes r if it
// implements [io.Closer]. On failure the caller retains ownership of r.
func NewSequentialGzipReader(r io.Reader, opts ...WarcRecordOption) (*SequentialGzipReader, error) {
	o := newOptions(opts...)
	if err := o.readerError(); err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, framingError(GzipHeader, "", err)
	}
	source, _ := r.(io.Closer)
	return &SequentialGzipReader{reader: newStreamReader(gz, 0, o), source: source}, nil
}

// Next reads one record, returning [io.EOF] at clean exhaustion. Close
// every returned record, including partial records returned with an error.
// A gzip integrity error can surface after the last record in a member.
func (r *SequentialGzipReader) Next() (SequentialRecord, error) {
	rec, err := r.reader.Next()
	return SequentialRecord{
		WarcRecord:         rec.WarcRecord,
		UncompressedOffset: rec.Offset,
		UncompressedSize:   rec.Size,
		Validation:         rec.Validation,
	}, err
}

// Records yields records until EOF or the first error. Exhaust the iterator
// to check all gzip trailers. Close each record even on error.
func (r *SequentialGzipReader) Records() iter.Seq2[SequentialRecord, error] {
	return func(yield func(SequentialRecord, error) bool) {
		for {
			rec, err := r.Next()
			if err == io.EOF {
				return
			}
			if !yield(rec, err) || err != nil {
				return
			}
		}
	}
}

// Close releases the decompressor and closes the source if possible.
// Closing early does not verify the remaining stream.
func (r *SequentialGzipReader) Close() error {
	err := r.reader.Close()
	if r.source != nil {
		err = errors.Join(err, r.source.Close())
	}
	return err
}
