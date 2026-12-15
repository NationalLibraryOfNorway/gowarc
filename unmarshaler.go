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
	"github.com/nationallibraryofnorway/gowarc/v5/internal/countingreader"
)

// Unmarshaler is the interface implemented by types that can unmarshal a WARC record.
// A new instance of Unmarshaler is created by calling [NewUnmarshaler].
// NewUnmarshaler accepts a number of options that can be used to control the unmarshalling process.
// See [WarcRecordOption] for details.
//
// Unmarshal parses the WARC record from the given reader and returns:
//   - record: the parsed [WarcRecord]. May be nil if a fatal error occurred.
//   - offset: the number of bytes that were discarded before the start of the record was found.
//   - validation: warnings from [ErrWarn] policies and any [SkippedBytesError]
//     from [WithRecordRecovery].
//   - err: a fatal error, if any. A nil err does not imply the record is fully valid;
//     check the validation slice for warnings.
//
// If the reader contains multiple records, Unmarshal parses the first record and returns.
// At a clean end of stream, Unmarshal returns [io.EOF]. CR and LF padding
// is allowed. Other bytes between records cause [ErrNoRecord] unless
// [WithRecordRecovery] is enabled. EOF in a signature or record causes
// [io.ErrUnexpectedEOF], regardless of the validation policy.
type Unmarshaler interface {
	Unmarshal(b *bufio.Reader) (record WarcRecord, offset int64, validation []error, err error)
}

// unmarshaler implements the Unmarshaler interface.
type unmarshaler struct {
	opts             *warcRecordOptions
	warcFieldsParser *warcfieldsParser
	gz               *gzip.Reader // Holds gzip reader for enabling reuse
	gzBuf            *bufio.Reader
}

func NewUnmarshaler(opts ...WarcRecordOption) Unmarshaler {
	o := newOptions(opts...)

	u := &unmarshaler{
		opts:             o,
		warcFieldsParser: &warcfieldsParser{Options: o, recordHeader: true},
	}
	return u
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
func scanRecordBoundary(b *bufio.Reader) (offset int64, compressed bool, err error) {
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
		case isGzipMagic(buf):
			return offset, true, nil
		case bytes.HasPrefix(warcMagic, buf) || bytes.HasPrefix(gzipMagic, buf):
			n++
		default:
			return offset, false, ErrNoRecord
		}
	}
}

func (u *unmarshaler) recordStart(b *bufio.Reader) (offset int64, compressed bool, validation []error, err error) {
	offset, compressed, err = scanRecordBoundary(b)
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
		skipped, gzipStart, scanErr := scanRecordBoundary(b)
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

// Unmarshal implements the Unmarshal method in the Unmarshaler interface.
func (u *unmarshaler) Unmarshal(b *bufio.Reader) (rec WarcRecord, offset int64, validation []error, err error) {
	offset, isGzip, validation, err := u.recordStart(b)
	if err != nil {
		return
	}
	// Once the signature is present, EOF cannot mean a clean boundary.
	defer func() {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
	}()

	var r *bufio.Reader
	var vErr error
	var buf []byte
	if isGzip {
		if u.gz == nil {
			u.gz, err = gzip.NewReader(b)
		} else {
			err = u.gz.Reset(b)
		}
		if err != nil {
			err = framingError(GzipHeader, "", err)
			return
		}
		u.gz.Multistream(false)

		defer func() {
			if err != nil {
				_ = u.gz.Close()
			}
		}()
		if u.gzBuf == nil {
			u.gzBuf = bufio.NewReader(u.gz)
		} else {
			u.gzBuf.Reset(u.gz)
		}
		r = u.gzBuf
	} else {
		r = b
	}

	lineNumber := 0

	// Find WARC version
	buf, err = r.ReadBytes('\n')
	if err != nil {
		err = framingError(RecordVersion, "", err)
		return
	}
	lineNumber++

	if !isWARCMagic(buf) {
		err = newSyntaxErrorAtLine("missing record version", lineNumber)
		return
	}

	var version *WarcVersion

	v := bytes.TrimSuffix(bytes.TrimSuffix(buf[5:], []byte{lf}), []byte{cr})
	if bytes.Equal(v, v1_0) {
		version = V1_0
	} else if bytes.Equal(v, v1_1) {
		version = V1_1
	} else {
		version = &WarcVersion{txt: string(bytes.TrimSpace(v))}
		vErr = fmt.Errorf("unsupported WARC version: %v", version)

		switch u.opts.errSpec {
		case ErrWarn:
			validation = append(validation, vErr)
		case ErrFail:
			err = vErr
			return
		}
	}

	if !bytes.HasSuffix(buf, crlf) && u.opts.errSyntax > ErrIgnore {
		sErr := newSyntaxErrorAtLine(
			fmt.Sprintf("missing carriage return on line %q", bytes.TrimSpace(buf)),
			lineNumber,
		)
		if u.opts.errSyntax == ErrFail {
			err = sErr
			return
		}
		validation = append(validation, sErr)
	}

	// Parse WARC header
	u.warcFieldsParser.lineNumber = lineNumber
	var wf *WarcFields
	var parseValidation []error
	wf, parseValidation, err = u.warcFieldsParser.Parse(r)
	validation = append(validation, parseValidation...)
	if err != nil {
		return
	}
	var rt RecordType
	var headerValidation []error
	rt, headerValidation, err = validateHeader(wf, version, u.opts)
	validation = append(validation, headerValidation...)
	if err != nil {
		return
	}

	record := &warcRecord{
		opts:       u.opts,
		version:    version,
		headers:    wf,
		recordType: rt,
	}

	defer func() {
		if err != nil {
			if cerr := record.Close(); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}
	}()

	if u.opts.headerOnly {
		err = drainBlock(r, wf)
	} else {
		var blockValidation []error
		blockValidation, err = record.readBlock(r)
		validation = append(validation, blockValidation...)
	}
	if err != nil {
		return
	}

	// Validate end of record marker
	buf, vErr = r.Peek(4)
	if vErr != nil {
		err = markerError(buf, vErr)
		return
	}
	if bytes.Equal(buf, crlfcrlf) {
		_, _ = r.Discard(4)
	} else if u.opts.headerOnly {
		vErr = fmt.Errorf("invalid end of record marker. Expected %q, was %q", crlfcrlf, buf)
	}
	if vErr != nil {
		switch u.opts.errSpec {
		case ErrFail:
			err = vErr
			return
		case ErrWarn:
			validation = append(validation, vErr)
		}
	}
	if isGzip {
		// Drain gzip reader to ensure gzip checksum is validated
		_, err = io.Copy(io.Discard, u.gz)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		if cerr := u.gz.Close(); err != nil || cerr != nil {
			err = framingError(GzipTrailer, "", errors.Join(err, cerr))
			return
		}
	}

	rec = record
	return
}

// blockSource remembers physical read failures even if a content parser
// interprets the failure as the end of its own bounded input.
type blockSource struct {
	r   io.Reader
	err error
}

func (s *blockSource) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	s.err = err
	return n, err
}

func (record *warcRecord) readBlock(r io.Reader) (validation []error, err error) {
	record.closer = func() error {
		if record.block != nil {
			return record.block.Close()
		}
		return nil
	}

	length, _ := record.headers.GetInt64(ContentLength)
	source := &blockSource{r: r}
	content := countingreader.NewLimited(source, length)
	defer func() {
		if source.err != nil {
			err = blockReadError(length, content.N(), source.err)
		}
	}()
	validation, err = record.parseBlock(content)
	if err != nil {
		return validation, err
	}

	digestValidation, err := record.ValidateDigest()
	validation = append(validation, digestValidation...)
	if err != nil {
		return validation, err
	}

	// Preserve HTTP bodies before advancing the shared stream, even when
	// validation is disabled.
	if _, ok := record.block.(HttpBlock); ok && content.N() < length {
		if err := record.block.Cache(); err != nil {
			return validation, err
		}
	}

	// Discard any remaining bytes in block not read by parseBlock.
	_, err = io.Copy(io.Discard, content)
	return validation, err
}

func drainBlock(r io.Reader, headers *WarcFields) error {
	length, err := parseHeaderDecimal(headers.Get(ContentLength))
	if err != nil {
		return newHeaderFieldError(ContentLength, err.Error())
	}
	n, err := io.Copy(io.Discard, io.LimitReader(r, length))
	return blockReadError(length, n, err)
}
