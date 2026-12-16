/*
 * Copyright 2021 National Library of Norway.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gowarc

import (
	"bufio"
	"errors"
	"io"
	"iter"
	"os"
	"sync"

	"github.com/klauspost/compress/gzip"
	"github.com/nationallibraryofnorway/gowarc/v6/internal/countingreader"
)

// ReadMode selects how gzip members are interpreted.
type ReadMode uint8

const (
	// RecordAligned requires one complete WARC per gzip member.
	RecordAligned ReadMode = iota
	// Sequential reads gzip members as a single decompressed stream.
	// Exhaust the iterator to verify all trailers. Plain files retain physical offsets.
	Sequential
)

// ReaderConfig configures archive framing independently of record validation.
type ReaderConfig struct {
	Mode   ReadMode
	Offset int64
}

// OffsetSpace identifies the byte stream measured by a Position.
type OffsetSpace uint8

const (
	Unknown OffsetSpace = iota
	Physical
	Uncompressed
)

// Position includes WARC framing and, for physical gzip ranges, the envelope.
type Position struct {
	Offset, Size int64
	Space        OffsetSpace
}

// PhysicalRange returns file coordinates only for physical positions.
func (p Position) PhysicalRange() (offset, size int64, ok bool) {
	if p.Space != Physical {
		return 0, 0, false
	}
	return p.Offset, p.Size, true
}

// Record represents a WARC record as read from a WARC file, including its
// position within the selected byte stream and any validation findings.
type Record struct {
	// WarcRecord is the parsed WARC record.
	WarcRecord WarcRecord
	Position
	// Validation includes [ErrWarn] findings and any [SkippedBytesError]
	// or [RawBlockFallbackError] from recovery.
	// Recovery findings are reported even with [WithNoValidation].
	Validation []error
}

// Close closes the underlying [WarcRecord], releasing any resources.
func (r Record) Close() error {
	if r.WarcRecord != nil {
		return r.WarcRecord.Close()
	}
	return nil
}

// Reader iterates records and owns its source after successful construction.
type Reader struct {
	source         io.Closer
	stream         *gzip.Reader
	initialOffset  int64
	decoder        *archiveDecoder
	countingReader *countingreader.Reader
	bufferedReader *bufio.Reader
}

var inputBufPool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, 1024*1024)
	},
}

// Open creates a new [Reader] from the supplied filename.
// The reader starts at cfg.Offset.
// The Reader can be configured with options. See [WarcRecordOption].
// On success, the caller must call [Reader.Close] to close the file.
func Open(filename string, cfg ReaderConfig, opts ...WarcRecordOption) (*Reader, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("is directory")
	}

	file, err := os.Open(filename) // For read access.
	if err != nil {
		return nil, err
	}

	reader, err := NewReader(file, cfg, opts...)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return reader, nil
}

// NewReader takes ownership of src on success. For a non-seeker, Offset
// labels the current position. For a seeker, it is an absolute seek target.
func NewReader(src io.Reader, cfg ReaderConfig, opts ...WarcRecordOption) (*Reader, error) {
	o := newOptions(opts...)
	if err := o.readerError(); err != nil {
		return nil, err
	}
	if cfg.Mode != RecordAligned && cfg.Mode != Sequential {
		return nil, errors.New("gowarc: unknown read mode")
	}
	if cfg.Mode == Sequential && cfg.Offset != 0 {
		return nil, errors.New("gowarc: sequential mode requires offset zero")
	}
	if s, ok := src.(io.Seeker); ok {
		if _, err := s.Seek(cfg.Offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	wf := &Reader{initialOffset: cfg.Offset}
	wf.source, _ = src.(io.Closer)
	space := Physical
	if cfg.Mode == Sequential {
		b := bufio.NewReader(src)
		// Padding belongs to the physical stream. Preserve its length for
		// plain records, but start gzip coordinates at decompressed byte zero.
		var magic []byte
		var err error
		for {
			magic, err = b.Peek(2)
			if err != nil && err != io.EOF {
				return nil, err
			}
			if len(magic) == 0 || (magic[0] != cr && magic[0] != lf) {
				break
			}
			_, _ = b.Discard(1)
			wf.initialOffset++
		}
		src = b
		if isGzipMagic(magic) {
			wf.initialOffset = 0
			wf.stream, err = gzip.NewReader(b)
			if err != nil {
				return nil, framingError(GzipHeader, "", err)
			}
			src = wf.stream
			space = Uncompressed
		}
	}
	wf.decoder = newDecoder(o, space)
	wf.countingReader = countingreader.New(src)
	wf.bufferedReader = inputBufPool.Get().(*bufio.Reader)
	wf.bufferedReader.Reset(wf.countingReader)
	return wf, nil
}

// Next reads the next [Record] from the Reader.
//
// The returned [Record] contains the parsed [WarcRecord], its byte offset and
// size within the selected byte stream, and any non-fatal validation findings.
//
// The returned values depend on the [ErrorPolicy] options set on the Reader:
//
//   - [ErrIgnore]: validation findings for this category are suppressed.
//
//   - [ErrWarn]: a [Record] is returned. Non-fatal validation findings
//     are collected in the [Record.Validation] slice, which should be inspected by the caller.
//
//   - [ErrFail]: the first validation failure is returned as err, and [Record.WarcRecord] may be nil.
//
//   - Mixed Policies: different [ErrorPolicy] values may be set per error category with
//     [WithSyntaxErrorPolicy], [WithSpecViolationPolicy] and [WithUnknownRecordTypePolicy].
//     The return values of Next are a mix of the above based on the configured policies.
//
// Boundary checks are independent of validation. After optional CR/LF padding,
// unexpected bytes cause [ErrNoRecord] unless [WithRecordRecovery] is enabled.
// In RecordAligned mode, additional non-padding data within a gzip member always causes
// [ErrGzipMemberTrailingData]. Use [Sequential] for shared members.
// Truncation returns an [IncompleteRecordError] wrapping [io.ErrUnexpectedEOF].
// With [WithPartialRecords], the returned record may contain a raw block even
// on error. The caller must close it.
// At a clean end of file, [Record.WarcRecord] is nil and err is [io.EOF].
func (wf *Reader) Next() (Record, error) {
	positionBefore := wf.initialOffset + wf.countingReader.N() - int64(wf.bufferedReader.Buffered())

	record, recordOffset, validation, err := wf.decoder.read(wf.bufferedReader)

	positionAfter := wf.initialOffset + wf.countingReader.N() - int64(wf.bufferedReader.Buffered())
	offset := positionBefore + recordOffset
	size := positionAfter - offset

	return Record{
		WarcRecord: record,
		Position:   Position{Offset: offset, Size: size, Space: wf.decoder.space},
		Validation: validation,
	}, err
}

// Records returns an iterator over all records in the WARC file.
//
// Each iteration yields a [Record] and an error. The iterator stops
// automatically at EOF. Errors are yielded once and stop iteration.
// Close each record, including any returned alongside an error when using
// [WithPartialRecords].
// Exhaust the iterator to check trailing bytes. See [WithRecordRecovery] for
// how to scan past unexpected bytes at record boundaries.
//
// Usage:
//
//	for rec, err := range reader.Records() {
//	    if err != nil {
//	        log.Fatal(errors.Join(err, rec.Close()))
//	    }
//	    fmt.Println(rec.WarcRecord.Type())
//	    rec.Close()
//	}
func (wf *Reader) Records() iter.Seq2[Record, error] {
	return func(yield func(Record, error) bool) {
		for {
			rec, err := wf.Next()
			if err == io.EOF {
				return
			}
			if !yield(rec, err) {
				return
			}
			if err != nil {
				return
			}
		}
	}
}

// Close releases the reader's buffer and closes the underlying stream if it
// implements [io.Closer].
func (wf *Reader) Close() error {
	if wf.bufferedReader == nil {
		return nil
	}
	wf.bufferedReader.Reset(nil)
	inputBufPool.Put(wf.bufferedReader)
	wf.bufferedReader = nil
	var err error
	if wf.stream != nil {
		err = wf.stream.Close()
	}
	if wf.source != nil {
		err = errors.Join(err, wf.source.Close())
	}
	return err
}
