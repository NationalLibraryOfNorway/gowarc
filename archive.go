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
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/gzip"
)

// archiveDecoder handles physical boundaries or the output of a multistream decoder.
type archiveDecoder struct {
	parser
	space OffsetSpace
	gz    *gzip.Reader
	gzBuf *bufio.Reader
}

func newDecoder(o *warcRecordOptions, space OffsetSpace) *archiveDecoder {
	return &archiveDecoder{space: space, parser: parser{opts: o, warcFieldsParser: warcfieldsParser{Options: o, recordHeader: true}}}
}

var gzipMagic = []byte{0x1f, 0x8b}

func isGzipMagic(magic []byte) bool {
	return bytes.HasPrefix(magic, gzipMagic)
}

func isWARCMagic(magic []byte) bool {
	return bytes.HasPrefix(magic, warcMagic)
}

// scanRecordBoundary leaves the signature buffered so the offset points to
// the first non-padding byte even on failure. Only EOF before a signature is clean.
func (u *archiveDecoder) scanRecordBoundary(b *bufio.Reader) (offset int64, compressed bool, err error) {
	for n := 1; ; {
		buf, err := b.Peek(n)
		if err == io.EOF && n > 1 {
			stage := WARCSignature
			if buf[0] == gzipMagic[0] {
				stage = GzipSignature
			}
			return offset, false, framingError(stage, fmt.Sprintf("truncated %s: got %q", stage, buf), err)
		}
		if err != nil {
			return offset, false, err
		}
		switch {
		case buf[0] == cr || buf[0] == lf:
			_, _ = b.Discard(1)
			offset++
		case isWARCMagic(buf):
			return offset, false, nil
		case u.space == Physical && isGzipMagic(buf):
			return offset, true, nil
		case bytes.HasPrefix(warcMagic, buf) || (u.space == Physical && bytes.HasPrefix(gzipMagic, buf)):
			n++
		default:
			return offset, false, ErrNoRecord
		}
	}
}

func (u *archiveDecoder) recordStart(b *bufio.Reader) (offset int64, compressed bool, validation []error, err error) {
	offset, compressed, err = u.scanRecordBoundary(b)
	if err == ErrNoRecord && !u.opts.recordRecovery {
		err = framingError(RecordBoundary, "expected start of record", err)
		return
	}
	if err != ErrNoRecord {
		return
	}

	// Keep the first bad offset if the stream ends without another record.
	first := offset
	for err == ErrNoRecord {
		_, _ = b.Discard(1)
		skipped, gzipStart, scanErr := u.scanRecordBoundary(b)
		offset += 1 + skipped
		compressed, err = gzipStart, scanErr
		if err == io.EOF {
			detail := fmt.Sprintf("scanned %d bytes without finding a record", offset-first)
			return first, false, nil, framingError(RecordBoundary, detail, ErrNoRecord)
		}
	}
	validation = append(validation, &SkippedBytesError{Count: offset - first})
	return
}

func (u *archiveDecoder) read(b *bufio.Reader) (rec WarcRecord, offset int64, validation []error, err error) {
	if err = u.opts.readerError(); err != nil {
		return
	}
	var frame recordFrame
	offset, compressed, validation, err := u.recordStart(b)
	if err == nil {
		var findings []error
		findings, err = u.readFrame(b, compressed, &frame)
		// Only recordStart may signal clean exhaustion to Records.
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		validation = append(validation, findings...)
	}
	if err != nil {
		err = frame.classifyIncomplete(b, err)
		if incomplete, ok := err.(*IncompleteRecordError); ok && u.opts.partialRecords && frame.raw != nil {
			rec, err = frame.partialRecord(incomplete)
			return
		}
	} else if frame.raw != nil {
		var findings []error
		findings, err = frame.parseStoredBlock()
		validation = append(validation, findings...)
	}
	if err != nil {
		if frame.record != nil {
			if cerr := frame.record.Close(); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}
		return
	}
	return frame.record, offset, validation, nil
}

func (u *archiveDecoder) readFrame(b *bufio.Reader, isGzip bool, frame *recordFrame) (validation []error, err error) {
	if !isGzip {
		return u.readRecord(b, frame)
	}
	frame.gzip = &gzipSource{r: b}
	if u.gz == nil {
		u.gz, err = gzip.NewReader(frame.gzip)
	} else {
		err = u.gz.Reset(frame.gzip)
	}
	if err != nil {
		err = framingError(GzipHeader, "", err)
		return
	}
	u.gz.Multistream(false)

	defer func() {
		if cerr := u.gz.Close(); cerr != nil && !errors.Is(err, cerr) {
			err = errors.Join(err, cerr)
		}
	}()
	if u.gzBuf == nil {
		u.gzBuf = bufio.NewReader(u.gz)
	} else {
		u.gzBuf.Reset(u.gz)
	}
	validation, err = u.readRecord(u.gzBuf, frame)
	if err == nil {
		err = checkGzipMemberEnd(u.gzBuf)
	}
	return
}

// Read through the same buffer as the parser so we see any read-ahead.
// With Multistream(false), EOF verifies the trailer and leaves the next
// member untouched.
func checkGzipMemberEnd(r *bufio.Reader) error {
	for {
		c, err := r.ReadByte()
		switch {
		case err == io.EOF:
			return nil
		case err != nil:
			return framingError(GzipTrailer, "", err)
		case c != cr && c != lf:
			return framingError(RecordBoundary, "", ErrGzipMemberTrailingData)
		}
	}
}
